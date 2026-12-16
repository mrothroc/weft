//go:build darwin || linux

package runtimecorrectness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// --- process execution and boundary parsing ---------------------------------

// rcCommand is one observed invocation of the selected binary.
type rcCommand struct {
	args   []string
	out    string
	stderr string
	code   int
}

// rcExec runs the selected binary in dir with env. A start failure is an
// instrument failure; a nonzero exit is a boundary result the caller asserts.
func rcExec(t *testing.T, dir string, env []string, timeout time.Duration, binary string, args ...string) rcCommand {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...) // #nosec G204 -- the explicitly selected capstone binary.
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 2 * time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("instrument timeout: %v: %v\nstdout:\n%s\nstderr:\n%s", args, ctx.Err(), rcExcerpt(out.String()), rcExcerpt(stderr.String()))
	}
	result := rcCommand{args: args, out: out.String(), stderr: stderr.String()}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("instrument start %v: %v", args, err)
		}
		result.code = exit.ExitCode()
	}
	return result
}

// rcFieldName matches one key=value token on a dispatch line. Dispatch values are
// either a JSON string (quoted, may contain spaces) or a bare token.
var rcFieldName = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=("(?:[^"\\]|\\.)*"|[^\s]*)`)

type rcLine struct {
	raw    string
	fields map[string]string
}

func (l rcLine) get(key string) string { return l.fields[key] }

func rcParse(out string) []rcLine {
	var lines []rcLine
	for _, raw := range strings.Split(out, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		fields := map[string]string{}
		for _, match := range rcFieldName.FindAllStringSubmatch(raw, -1) {
			value := strings.TrimPrefix(match[2], `"`)
			value = strings.TrimSuffix(value, `"`)
			fields[match[1]] = value
		}
		lines = append(lines, rcLine{raw: raw, fields: fields})
	}
	return lines
}

// rcTerminal returns the single terminal outcome= record, identified by the ad
// hoc placement so a gate record's own outcome= is not mistaken for it.
func rcTerminal(t *testing.T, out string) rcLine {
	t.Helper()
	var terminals []rcLine
	for _, line := range rcParse(out) {
		if line.get("outcome") != "" && line.get("placement") == "adhoc" {
			terminals = append(terminals, line)
		}
	}
	if len(terminals) != 1 {
		t.Fatalf("expected exactly one terminal outcome line, got %d in:\n%s", len(terminals), rcExcerpt(out))
	}
	return terminals[0]
}

// rcHistoryRow is one tasks.list_status_history entry, read as CLI JSON.
type rcHistoryRow struct {
	TaskID       string `json:"task_id"`
	OldStatus    string `json:"old_status"`
	NewStatus    string `json:"new_status"`
	ChangedBy    string `json:"changed_by"`
	ChangeReason string `json:"change_reason"`
	ChangedAt    string `json:"changed_at"`
}

// rcStatusHistory reads the durable status history through the CLI.
func rcStatusHistory(t *testing.T, binary, root, dbPath string, env []string, taskID string) []rcHistoryRow {
	t.Helper()
	r := rcExec(t, root, env, 20*time.Second, binary, "--db", dbPath, "tasks", "list_status_history", "--task-id", taskID)
	if r.code != 0 {
		t.Fatalf("tasks list_status_history exit=%d\nstdout:\n%s\nstderr:\n%s", r.code, rcExcerpt(r.out), rcExcerpt(r.stderr))
	}
	var page struct {
		History []rcHistoryRow `json:"history"`
	}
	e2eutil.DecodeJSON(t, r.out, &page)
	return page.History
}

// rcOneTransition requires exactly one history row entering want from a
// different status and returns it. A transition recorded more than once is a
// fixture failure, not something a caller may paper over.
func rcOneTransition(t *testing.T, rows []rcHistoryRow, want string) rcHistoryRow {
	t.Helper()
	var found []rcHistoryRow
	for _, row := range rows {
		if row.NewStatus == want && row.OldStatus != want {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one status-history row entering %q, got %d: %+v", want, len(found), rows)
	}
	return found[0]
}

// --- ad hoc dispatch fixture -------------------------------------------------

// rcAdhoc is one isolated ad hoc orchestration scenario: a committed git project
// (the run's source root), a private HOME/runtime/cache, and a private bin
// holding the shared engine stubs.
type rcAdhoc struct {
	base, root, home, runtime, bin, witness, cache string
	db, daemonDB                                   string
	env                                            []string
	binary, project, task                          string
}

func newRCAdhoc(t *testing.T, binary, processYAML string) *rcAdhoc {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &rcAdhoc{
		base:    base,
		root:    filepath.Join(base, "project"),
		home:    filepath.Join(base, "home"),
		runtime: filepath.Join(base, "runtime"),
		bin:     filepath.Join(base, "bin"),
		witness: filepath.Join(base, "witness"),
		cache:   filepath.Join(base, "cache"),
		binary:  binary,
	}
	f.db = filepath.Join(f.root, ".weft", "sdlc.db")
	f.daemonDB = filepath.Join(f.root, ".weft", "daemon.db")
	for _, dir := range []string{f.root, f.home, f.runtime, f.bin, f.witness, f.cache} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{f.home, f.runtime} {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	rcSeedProject(t, f.root, processYAML)
	e2eutil.InstallOrchestrationEngines(t, f.bin)
	f.env = rcAdhocEnv(t, f)
	for _, key := range []string{"tmp", "xdg-config", "xdg-cache", "xdg-data", "xdg-state"} {
		if err := os.MkdirAll(filepath.Join(base, key), 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.project = rcID(t, f.object(t, "projects", "create", "--name", "rc ad hoc orchestration"))
	f.task = rcID(t, f.object(t,
		"tasks", "create",
		"--project-id", f.project,
		"--name", "rc design-resume refusal",
		"--description", "Design and implement the fixture result for the Runtime correctness I capstone.",
		"--acceptance-criteria", "The design-resume rejection is recorded",
	))
	return f
}

func rcAdhocEnv(t *testing.T, f *rcAdhoc) []string {
	t.Helper()
	return e2eutil.BuildTestEnv(f.home, f.db,
		"WEFT_RUNTIME_DIR="+f.runtime,
		"WEFT_BUNDLED_PLUGIN_CACHE="+f.cache,
		"WEFT_MCP_DISABLE_STALENESS_CHECK=1",
		"WEFT_LOG_LEVEL=ERROR",
		"WEFT_API_URL=http://127.0.0.1:1",
		"WEFT_WORKER_API_URL=http://127.0.0.1:1",
		"TMPDIR="+filepath.Join(f.base, "tmp"),
		"XDG_CONFIG_HOME="+filepath.Join(f.base, "xdg-config"),
		"XDG_CACHE_HOME="+filepath.Join(f.base, "xdg-cache"),
		"XDG_DATA_HOME="+filepath.Join(f.base, "xdg-data"),
		"XDG_STATE_HOME="+filepath.Join(f.base, "xdg-state"),
		"GOTOOLCHAIN=auto",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_COUNT=0",
		"GIT_TERMINAL_PROMPT=0",
		"GOCACHE="+rcGoCache(t),
		"PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"AO_WITNESS="+f.witness,
	)
}

func rcGoCache(t *testing.T) string {
	t.Helper()
	binary, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("instrument failure: the fixture needs the go toolchain on PATH: %v", err)
	}
	out, err := exec.Command(binary, "env", "GOCACHE").Output() // #nosec G204 -- read-only toolchain query.
	if err != nil {
		t.Fatalf("instrument failure: go env GOCACHE: %v", err)
	}
	cache := strings.TrimSpace(string(out))
	if cache == "" {
		t.Fatal("instrument failure: go env GOCACHE reported no build cache")
	}
	return cache
}

func rcSeedProject(t *testing.T, root, processYAML string) {
	t.Helper()
	rcWrite(t, filepath.Join(root, "go.mod"), "module example.invalid/rc-fixture\n\ngo 1.24.0\n", 0600)
	rcWrite(t, filepath.Join(root, "rc.go"), "package fixture\n\n// Answer is the fixture's compiled behaviour.\nfunc Answer() int { return 1 }\n", 0600)
	rcWrite(t, filepath.Join(root, "rc_test.go"), "package fixture\n\nimport \"testing\"\n\nfunc TestAnswer(t *testing.T) {\n\tif Answer() != 1 {\n\t\tt.Fatal(Answer())\n\t}\n}\n", 0600)
	rcWrite(t, filepath.Join(root, "rc-result.txt"), "base\n", 0600)
	// .weft/plugins holds a project-local plugin installation: it is an input to
	// the run, not work the run produced, so it must not read as an untracked
	// change in the provisioned workspace.
	rcWrite(t, filepath.Join(root, ".gitignore"), ".weft/*.db\n.weft/*.db-*\n.weft/run-sessions/\n.weft/plugins/\n.weft/artifacts/\n", 0600)
	rcWrite(t, filepath.Join(root, ".weft", "process.yaml"), processYAML, 0600)
	rcWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), e2eutil.OrchestrationDaemonConfig, 0600)

	rcGit(t, root, "init", "-q", "-b", "main")
	rcGit(t, root, "add", ".")
	rcGit(t, root,
		"-c", "user.name=RCFixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
		"commit", "-qm", "fixture base")
}

func (f *rcAdhoc) cli(t *testing.T, args ...string) rcCommand {
	t.Helper()
	return rcExec(t, f.root, f.env, 60*time.Second, f.binary, append([]string{"--db", f.db}, args...)...)
}

func (f *rcAdhoc) run(t *testing.T, args ...string) string {
	t.Helper()
	r := f.cli(t, args...)
	if r.code != 0 {
		t.Fatalf("CLI %v exit=%d\nstdout:\n%s\nstderr:\n%s", args, r.code, rcExcerpt(r.out), rcExcerpt(r.stderr))
	}
	return r.out
}

func (f *rcAdhoc) object(t *testing.T, args ...string) map[string]any {
	t.Helper()
	return e2eutil.DecodeObject(t, f.run(t, args...))
}

// dispatch runs the ad hoc placement under test.
func (f *rcAdhoc) dispatch(t *testing.T) rcCommand {
	t.Helper()
	return rcExec(t, f.root, f.env, 120*time.Second, f.binary,
		"tasks", "dispatch", f.task, "--placement", "adhoc", "--executor", "codex", "--root", f.root)
}

// --- small helpers -----------------------------------------------------------

func rcWrite(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func rcGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixture-owned repository.
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_COUNT=0", "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func rcID(t *testing.T, object map[string]any) string {
	t.Helper()
	id, ok := object["id"].(string)
	if !ok || id == "" {
		t.Fatalf("envelope has no id: keys=%v", rcKeys(object))
	}
	return id
}

func rcKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	return keys
}

func rcExcerpt(text string) string {
	const limit = 1024
	if len(text) > limit {
		return text[:limit] + " [truncated]"
	}
	return text
}

// rcWorkerID reads the started worker's identity from its runtime-registry file
// (a file listing, not a package API) so the history actor can be compared to
// the identity the test actually started.
func rcWorkerID(t *testing.T, env *e2eutil.LocalWorkerEnv) string {
	t.Helper()
	dir := e2eutil.WorkerRuntime(t, env.Home, nil).Workers()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read worker registry %s: %v", dir, err)
	}
	var id string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name())) // #nosec G304 -- fixture-owned runtime registry.
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			WorkerID string `json:"worker_id"`
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatalf("decode worker registry %s: %v", entry.Name(), err)
		}
		if record.WorkerID == "" {
			continue
		}
		if id != "" && id != record.WorkerID {
			t.Fatalf("more than one worker registered: %q and %q", id, record.WorkerID)
		}
		id = record.WorkerID
	}
	if id == "" {
		t.Fatalf("no worker id in registry %s", dir)
	}
	return id
}
