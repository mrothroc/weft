//go:build darwin || linux

package pluginplacement

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// placementManifest is appended to the staged weft-local manifest. The
// placement component must share the plugin instance that owns storage and
// the daemon task lifecycle, so the reference plugin keeps weft-local's name.
const placementManifest = `  placement:
    enabled: %s
    capabilities:
      - name: placement:ref-edge
        category: worker
        trust: cloud
        label: "Reference named placement (capstone fixture)"
`

// Ledger mirrors testdata/refplugin's on-disk record.
type Ledger struct {
	Runs map[string]*LedgerRun `json:"runs"`
}

type LedgerRun struct {
	Accepted struct {
		RunAdmission struct {
			RunID     string `json:"run_id"`
			Placement string `json:"placement"`
		} `json:"run_admission"`
		AdmissionKey string `json:"admission_key"`
	} `json:"accepted"`
	Enqueues     int `json:"enqueues"`
	Uploads      int `json:"uploads"`
	Acquisitions []struct {
		RunID                string `json:"run_id"`
		ProviderAdmissionKey string `json:"provider_admission_key"`
		Placement            string `json:"placement"`
		Attempt              uint64 `json:"attempt"`
	} `json:"acquisitions"`
	Launches         int             `json:"launches"`
	States           []string        `json:"states"`
	Reports          []string        `json:"reports"`
	RunError         string          `json:"run_error"`
	Terminal         json.RawMessage `json:"terminal"`
	TerminalReads    int             `json:"terminal_reads"`
	UploadReturnedAt time.Time       `json:"upload_returned_at"`
	LaunchedAt       time.Time       `json:"launched_at"`
	TerminalAt       time.Time       `json:"terminal_at"`
	JobPID           int             `json:"job_pid"`
}

// sole returns the ledger's one run and its provider admission key.
func (l Ledger) sole(t *testing.T) (*LedgerRun, string) {
	t.Helper()
	if len(l.Runs) != 1 {
		t.Fatalf("provider admitted %d runs, want exactly 1", len(l.Runs))
	}
	for key, run := range l.Runs {
		return run, key
	}
	return nil, ""
}

func buildRefPlugin(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "refplugin")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", path, "./test/e2e/capstones/pluginplacement/testdata/refplugin")
	cmd.Dir = e2eutil.FindRepoRoot()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build reference plugin: %v\n%s", err, out)
	}
	return path
}

// countingEngine is the publication engine plus one line per launch. A held
// engine waits for the release file before doing any work.
func countingEngine(t *testing.T, f *e2eutil.PublicationFixture, held bool) {
	t.Helper()
	script := strings.ReplaceAll(strings.ReplaceAll(e2eutil.PublicationEngineScript, "@OBS@", f.Observation), "@FAULT@", "")
	prelude := "set -eu\necho launch >> '" + f.Observation + "/launches'\n"
	if held {
		prelude += "while [ ! -f '" + f.Observation + "/release' ]; do sleep 0.05; done\n"
	}
	script = strings.Replace(script, "set -eu\n", prelude, 1)
	executortest.WriteFakeEngine(t, filepath.Join(f.Env.Root, "bin", "codex"), executortest.WithReadinessArgv(script, "login", "status"))
}

func engineLaunches(f *e2eutil.PublicationFixture) int {
	data, err := os.ReadFile(filepath.Join(f.Observation, "launches"))
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "launch\n")
}

type refProject struct {
	*e2eutil.PublicationFixture
	pluginDir  string
	pluginRoot *os.Root
}

// newRefProject installs the reference plugin user-level, outside the project
// tree, where named placement trusts it.
func newRefProject(t *testing.T, binary string) *refProject {
	t.Helper()
	f := e2eutil.NewPublicationWorkspace(t, false, e2eutil.PublicationBaseWorkflow, "")
	countingEngine(t, f, true)
	dir := filepath.Join(plugin.UserPluginDirectory(f.Env.Home), "weft-local")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local")
	if err := os.CopyFS(dir, os.DirFS(staged)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.WriteFile("bin/weft-local", data, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &refProject{PublicationFixture: f, pluginDir: dir, pluginRoot: root}
	p.setPlacementEnabled(t, true)
	t.Cleanup(func() {
		// The detached job must never outlive the test, however it ended.
		p.reapJobs(t)
		if !t.Failed() {
			return
		}
		for _, name := range []string{"errors.log", "state.json"} {
			data, err := os.ReadFile(filepath.Join(dir, "state", name))
			t.Logf("provider %s (err=%v):\n%s", name, err, data)
		}
	})
	return p
}

func (p *refProject) setPlacementEnabled(t *testing.T, enabled bool) {
	t.Helper()
	staged := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local", "plugin.yaml")
	base, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	text := string(base)
	const anchor = "\nbundle:\n"
	if strings.Count(text, anchor) != 1 {
		t.Fatalf("staged manifest no longer has exactly one top-level bundle section after components")
	}
	value := "false"
	if enabled {
		value = "true"
	}
	text = strings.Replace(text, anchor, "\n"+strings.Replace(placementManifest, "%s", value, 1)+anchor, 1)
	if err := p.pluginRoot.WriteFile("plugin.yaml", []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (p *refProject) ledger(t *testing.T) Ledger {
	t.Helper()
	ledger := Ledger{Runs: map[string]*LedgerRun{}}
	data, err := os.ReadFile(filepath.Join(p.pluginDir, "state", "state.json"))
	if os.IsNotExist(err) {
		return ledger
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &ledger); err != nil {
		t.Fatalf("provider ledger: %v\n%s", err, data)
	}
	return ledger
}

// markers are the paths a fixture process names in its command line: the
// plugin install (the job) and the project (the engine under bin/).
func (p *refProject) markers() []string {
	var out []string
	for _, path := range []string{p.pluginDir, p.Env.Root} {
		out = append(out, path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
			out = append(out, resolved)
		}
	}
	return out
}

// sessionMembers lists the live processes in a job's session that belong to
// this fixture. The job runs in its own session and each engine in its own
// process group inside it, so the session is the unit to reap. A process is
// only reported when its command names this fixture, so a reused pid from
// another test is never touched.
func (p *refProject) sessionMembers(t *testing.T, sid int) []int {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-o", "pid=", "-o", "command=").Output()
	if err != nil {
		t.Fatalf("list processes: %v", err)
	}
	var members []int
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		if got, err := unix.Getsid(pid); err != nil || got != sid {
			continue
		}
		command := strings.Join(fields[1:], " ")
		for _, marker := range p.markers() {
			if strings.Contains(command, marker) {
				members = append(members, pid)
				break
			}
		}
	}
	return members
}

// reapJobs kills every recorded job's session and waits until no fixture
// process remains in it and the job pid itself is gone.
func (p *refProject) reapJobs(t *testing.T) {
	t.Helper()
	for _, run := range p.ledger(t).Runs {
		if run.JobPID <= 0 {
			continue
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			members := p.sessionMembers(t, run.JobPID)
			if len(members) == 0 && !p.isJob(run.JobPID) {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("detached job session %d still has processes %v", run.JobPID, members)
				break
			}
			for _, pid := range members {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// Any engine that escaped the session exits on the release file.
	p.releaseEngine(t)
}

// isJob reports whether pid is still a fixture process. A zombie or a reused
// pid no longer names this fixture.
func (p *refProject) isJob(pid int) bool {
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	for _, marker := range p.markers() {
		if strings.Contains(string(out), marker) {
			return true
		}
	}
	return false
}

func (p *refProject) releaseEngine(t *testing.T) {
	t.Helper()
	e2eutil.WritePublicationFixture(t, filepath.Join(p.Observation, "release"), "release", 0o600)
}

// awaitTerminal waits for the detached job to record its terminal receipt.
func (p *refProject) awaitTerminal(t *testing.T, key string) *LedgerRun {
	t.Helper()
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		run := p.ledger(t).Runs[key]
		if run != nil && (run.Terminal != nil || run.RunError != "") {
			if run.RunError != "" {
				t.Fatalf("provider job failed: %s", run.RunError)
			}
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("provider job recorded no terminal within %s", e2eutil.WorkerTerminalTimeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// effectSnapshot is every place a dispatch could leave a trace: the task row
// and its queue, the host's admission journal, the provider's ledger and
// workspaces, the engine and the host's terminal observations.
type effectSnapshot struct {
	TaskStatus, TaskClaimedBy                    string
	QueueRows, Admissions, Submissions           int
	Observations, ProviderRuns, ProviderEnqueues int
	ProviderWorkspaces, EngineLaunches           int
}

func (p *refProject) effects(t *testing.T, task string) effectSnapshot {
	t.Helper()
	var s effectSnapshot
	row := p.Env.GetTask(t, task)
	s.TaskStatus, s.TaskClaimedBy = row.Status, row.ClaimedBy
	if err := p.Env.DB.QueryRow(`SELECT count(*) FROM task_queue WHERE task_id=?`, task).Scan(&s.QueueRows); err != nil {
		t.Fatal(err)
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(p.Env.Root, ".weft", "daemon.db"))
	for query, dest := range map[string]*int{
		`SELECT count(*) FROM dispatch_admissions`:                      &s.Admissions,
		`SELECT count(*) FROM dispatch_enqueue_submissions`:             &s.Submissions,
		`SELECT count(*) FROM dispatch_placement_terminal_observations`: &s.Observations,
	} {
		if err := db.QueryRow(query).Scan(dest); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	ledger := p.ledger(t)
	s.ProviderRuns = len(ledger.Runs)
	for _, run := range ledger.Runs {
		s.ProviderEnqueues += run.Enqueues
	}
	entries, err := os.ReadDir(filepath.Join(p.pluginDir, "state", "workspaces"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	s.ProviderWorkspaces = len(entries)
	s.EngineLaunches = engineLaunches(p.PublicationFixture)
	return s
}

func (p *refProject) dispatch(task, key string) (string, error) {
	out, err := p.CLI("tasks", "dispatch", task, "--placement", "ref-edge", "--executor", "codex", "--admission-key", key, "--root", p.Env.Root)
	return string(out), err
}
