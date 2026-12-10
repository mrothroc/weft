//go:build unix

package capstones

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/process"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// asDesignGatePath is arm (b): the stock lifecycle graph with a no-output
// fixture for its design gate. A task created
// with needs_design runs the DESIGN stage first (b1), and entering
// implementation without an approved design review is refused and FAILS the
// task rather than reading as success (b2). A recorded audited design clear is
// named in that refusal and still does not satisfy the gate (b2-clear).
func asDesignGatePath(t *testing.T, binary string) {
	t.Run("b1_design_run_not_refused", func(t *testing.T) { asDesignRunNotRefused(t, binary) })
	t.Run("b2_implementation_entry_refused", func(t *testing.T) { asImplementationEntryRefused(t, binary) })
	t.Run("b2_audited_clear_named", func(t *testing.T) { asAuditedClearNamed(t, binary) })
}

// asStartDesignRun creates a needs_design task, enqueues it, starts a worker
// whose fake codex BLOCKS on the release file, and waits until the design run
// has started. It returns the fixture and task id with the engine still blocked.
func asStartDesignRun(t *testing.T, binary, title string) (*asFixture, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newASFixture(t, binary)
	asDesignLifecycleWithoutArtifacts(t, f)
	p := f.cli.Project(t)
	taskID := asTaskNeedsDesign(t, &f.cli, p, title)
	result := f.enqueue(t, map[string]any{"task_id": taskID})
	if result.IsError {
		t.Fatalf("needs_design enqueue must be admitted; refused: %s", result.Content[0].Text)
	}
	f.startWorker(t)
	lines := f.waitExecLines(t, 2, 30*time.Second)
	if !asHasLine(lines, "start "+taskID) {
		t.Fatalf("no design run start line for %s; exec log=%v", taskID, lines)
	}
	if !asHasLine(lines, "prompt "+taskID+" design") {
		t.Fatalf("the first engine prompt is not the DESIGN stage; exec log=%v", lines)
	}
	return f, taskID
}

// asDesignRunNotRefused is b1: while the engine is blocked inside the design
// run, the task is in needs_design (not refused, not failed), the queue row is
// leased, and the run is still alive.
func asDesignRunNotRefused(t *testing.T, binary string) {
	t.Helper()
	f, taskID := asStartDesignRun(t, binary, "as b1")
	if got := f.taskStatus(t, taskID); got != "needs_design" {
		t.Errorf("b1: task status=%q want needs_design (the design run must not be refused)", got)
	}
	if got := f.queueStatus(t, taskID); got != "leased" {
		t.Errorf("b1: queue status=%q want leased", got)
	}
	f.releaseEngine(t)
}

// asImplementationEntryRefused is b2: after the design run releases, the run
// advances to implementation entry, where approved_design_if_required refuses.
// The task must FAIL (blocked), the claim clear, exactly ONE transition into
// blocked exist, the refusal be REPORT_REFUSED naming the precondition, and the
// engine must never have run an implementation prompt.
func asImplementationEntryRefused(t *testing.T, binary string) {
	t.Helper()
	f, taskID := asStartDesignRun(t, binary, "as b2")
	f.releaseEngine(t)
	f.waitQueueTerminal(t, taskID, 60*time.Second)

	if got := f.taskStatus(t, taskID); got != "blocked" {
		t.Errorf("b2: task status=%q want blocked", got)
	}
	if got := f.claim(t, taskID); got != "" {
		t.Errorf("b2: claim not cleared: claimed_by=%q", got)
	}
	blocked := f.blockedTransitions(t, taskID)
	if len(blocked) != 1 {
		t.Errorf("b2: blocked transitions=%d want exactly 1; all=%v", len(blocked), f.transitions(t, taskID))
	}
	reason := ""
	if len(blocked) == 1 {
		reason = blocked[0].Reason
	}
	t.Logf("b2 REFUSAL REASON (status history, changed_by=%s): %s", blockedChangedBy(blocked), reason)
	for _, want := range []string{
		"REPORT_REFUSED",
		"approved design review",
		"design path",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("b2 refusal reason missing %q; reason=%s", want, reason)
		}
	}
	// The receipt is the durable, structured record of the same refusal.
	receipt := f.progressFailure(t, taskID)
	if receipt == nil {
		t.Fatalf("b2: no progress_report_failure receipt")
	}
	if receipt.Outcome != "refused" {
		t.Errorf("b2: receipt outcome=%q want refused", receipt.Outcome)
	}
	if !strings.Contains(receipt.Cause, "approved design review") {
		t.Errorf("b2: receipt cause missing the precondition; cause=%s", receipt.Cause)
	}
	lines := f.execLines(t)
	if !asHasLine(lines, "start "+taskID) {
		t.Errorf("b2: no start line; exec log=%v", lines)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "prompt "+taskID+" ") && line != "prompt "+taskID+" design" {
			t.Errorf("b2: the engine received a non-design prompt %q; exec log=%v", line, lines)
		}
	}
}

// asAuditedClearNamed is b2-clear: a needs_design task is cleared through the
// CLI (needs_design -> todo, design_cleared_by + design_cleared_reason) and
// dispatched from todo. The implementation entry is still refused, and that
// refusal names the audited design clear and the operator override remedy.
func asAuditedClearNamed(t *testing.T, binary string) {
	t.Helper()
	f := newASFixture(t, binary)
	p := f.cli.Project(t)
	taskID := asTaskNeedsDesign(t, &f.cli, p, "as b2 clear")
	f.cli.Run(t, "tasks", "update", "--task-id", taskID,
		"--update-fields", `{"status":"todo"}`,
		"--json", `{"design_cleared_by":"operator","design_cleared_reason":"handoff to implementer"}`)
	if got := f.taskStatus(t, taskID); got != "todo" {
		t.Fatalf("instrument: audited clear did not land; status=%q", got)
	}
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	if result := f.enqueue(t, map[string]any{"task_id": taskID, "model": "gpt-5"}); result.IsError {
		t.Fatalf("audited-clear task enqueue must be admitted; refused: %s", result.Content[0].Text)
	}
	f.startWorker(t)
	f.releaseEngine(t)
	f.waitQueueTerminal(t, taskID, 60*time.Second)

	if got := f.taskStatus(t, taskID); got != "blocked" {
		t.Errorf("b2-clear: task status=%q want blocked", got)
	}
	blocked := f.blockedTransitions(t, taskID)
	if len(blocked) != 1 {
		t.Errorf("b2-clear: blocked transitions=%d want exactly 1; all=%v", len(blocked), f.transitions(t, taskID))
	}
	reason := ""
	if len(blocked) == 1 {
		reason = blocked[0].Reason
	}
	t.Logf("b2-clear REFUSAL REASON: %s", reason)
	for _, want := range []string{
		"REPORT_REFUSED",
		"an audited design clear (design_cleared_by + design_cleared_reason) is recorded",
		"does not satisfy approved_design_if_required",
		"audited operator override approval",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("b2-clear refusal missing %q; reason=%s", want, reason)
		}
	}
	receipt := f.progressFailure(t, taskID)
	if receipt == nil || receipt.Outcome != "refused" {
		t.Errorf("b2-clear: receipt=%+v want outcome refused", receipt)
	}
}

// asProgressFailure is the decoded notes JSON of a progress_report_failure row.
type asProgressFailure struct {
	Outcome          string `json:"outcome"`
	AttemptedMessage string `json:"attempted_message"`
	Cause            string `json:"cause"`
}

// asTransition mirrors the plugin's status-log row shape (read-only).
type asTransition struct {
	FromStatus string `json:"from_status"`
	ToStatus   string `json:"to_status"`
	ChangedBy  string `json:"changed_by"`
	Reason     string `json:"reason"`
}

func blockedChangedBy(blocked []asTransition) string {
	if len(blocked) == 0 {
		return ""
	}
	return blocked[0].ChangedBy
}

func asHasLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// transitions reads the task's status history read-only (the same rows the
// plugin's approvedDesignIfRequired precondition scans).
func (f *asFixture) transitions(t *testing.T, taskID string) []asTransition {
	t.Helper()
	rows, err := f.db.Query(`SELECT from_status, to_status, changed_by, reason FROM task_status_log WHERE task_id=? ORDER BY changed_at`, taskID)
	if err != nil {
		t.Fatalf("status log: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []asTransition
	for rows.Next() {
		var tr asTransition
		if err := rows.Scan(&tr.FromStatus, &tr.ToStatus, &tr.ChangedBy, &tr.Reason); err != nil {
			t.Fatal(err)
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *asFixture) blockedTransitions(t *testing.T, taskID string) []asTransition {
	t.Helper()
	var out []asTransition
	for _, tr := range f.transitions(t, taskID) {
		if tr.ToStatus == "blocked" {
			out = append(out, tr)
		}
	}
	return out
}

// progressFailure decodes the last progress_report_failure receipt, or nil.
func (f *asFixture) progressFailure(t *testing.T, taskID string) *asProgressFailure {
	t.Helper()
	var notes string
	err := f.db.QueryRow(`SELECT notes FROM task_progress WHERE task_id=? AND notes LIKE '%progress_report_failure%' ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&notes)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		t.Fatalf("task_progress: %v", err)
	}
	var receipt asProgressFailure
	if err := json.Unmarshal([]byte(notes), &receipt); err != nil {
		t.Fatalf("progress receipt notes: %v raw=%s", err, notes)
	}
	return &receipt
}

// claim reads the task's current claimant ("" when cleared).
func (f *asFixture) claim(t *testing.T, taskID string) string {
	t.Helper()
	var claimedBy string
	if err := f.db.QueryRow(`SELECT claimed_by FROM tasks WHERE id=?`, taskID).Scan(&claimedBy); err != nil {
		t.Fatalf("claim: %v", err)
	}
	return claimedBy
}

// queueStatus reads the single queue row's status.
func (f *asFixture) queueStatus(t *testing.T, taskID string) string {
	t.Helper()
	var status string
	err := f.db.QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, taskID).Scan(&status)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatalf("queue status: %v", err)
	}
	return status
}

// waitQueueTerminal polls (no sleeps as barriers) until the queue row reaches a
// terminal status, then returns it.
func (f *asFixture) waitQueueTerminal(t *testing.T, taskID string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		last = f.queueStatus(t, taskID)
		if last == "failed" || last == "completed" {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("queue row for %s never reached a terminal status; last=%q", taskID, last)
	return ""
}

// startWorker runs `weft worker start` with the selected capstone binary.
//
// It is the capstone's OWN start rather than e2eutil.AFStartWorkerWithBinary:
// that helper kills only the direct `weft worker` process, so the fake engine —
// the worker's grandchild — survives and, if it is still blocked on the release
// file when TempDir removes the root, spins forever leaking one process per
// run. This version runs the worker in its own process group and tears it down
// through asStopProcessGroup, so the whole tree (worker, plugin child, engine)
// is reaped before the fixture root is removed.
func (f *asFixture) startWorker(t *testing.T) {
	t.Helper()
	stop := asStartWorker(t, f)
	f.workerStop = stop
}

// asStartWorker mirrors e2eutil.AFStartWorkerWithBinary's command, cwd, env,
// stderr log and registry-JSON boot signal, but with Setpgid + group teardown.
// The returned stop is idempotent.
func asStartWorker(t *testing.T, f *asFixture) func() {
	t.Helper()
	// exec.Command, not CommandContext: a context cancel would SIGKILL only the
	// leader before the group gets its graceful SIGTERM.
	cmd := exec.Command(f.binary, "worker", "start", "--silent", "--quiet") // #nosec G204 -- test-selected binary in an isolated root.
	cmd.Dir, cmd.Env = f.cli.Root, f.cli.Env
	// Plugin stderr is forwarded by the host at DEBUG, after transport redaction.
	cmd.Env = e2eutil.SetEnv(cmd.Env, "WEFT_LOG_LEVEL", "DEBUG")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderrPath := filepath.Join(f.cli.Root, "worker-stderr.log")
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start worker: %v", err)
	}
	e2eutil.RecordDaemonGroup(cmd.Process.Pid)
	f.workerPID = cmd.Process.Pid
	exited := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(exited) }()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			asStopProcessGroup(t, cmd, exited, stderrPath, "worker")
			if data, rerr := os.ReadFile(stderrPath); rerr == nil && len(data) > 0 {
				if t.Failed() {
					t.Logf("worker stderr (including plugin diagnostics):\n%s", data)
				} else {
					t.Logf("worker stderr tail: %s", asTail(string(data), 20))
				}
			}
		})
	}
	// Registered BEFORE the readiness poll so a boot failure still tears down the
	// group; t.Cleanup is LIFO, so this runs before the fixture root's RemoveAll.
	t.Cleanup(stop)

	// `weft worker start` publishes a runtime-registry entry under
	// <root>/.weft/runtime/workers once it has finished setup and is about to
	// run. Its appearance is the boot signal.
	workersDir := e2eutil.WorkerRuntime(t, f.cli.Root, cmd.Env).Workers()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if entries, derr := os.ReadDir(workersDir); derr == nil {
			for _, ent := range entries {
				if strings.HasSuffix(ent.Name(), ".json") {
					return stop
				}
			}
		}
		select {
		case <-exited:
			t.Fatalf("worker exited before startup: %v\nstderr:\n%s", waitErr, stderrPath)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for worker runtime registry entry\nstderr:\n%s", stderrPath)
	return stop
}

// stopWorker ends the `weft worker start` process started by startWorker. It is
// idempotent (the stop func is once-guarded) and safe when no worker started.
func (f *asFixture) stopWorker(t *testing.T) {
	t.Helper()
	if f.workerStop != nil {
		f.workerStop()
	}
}

// stopWorkerGracefully ends the `weft worker start` process started by
// startWorker in a way that lets the worker DEREGISTER before it dies.
//
// SIGTERM is delivered to the worker PID only, NOT its process group. The plugin
// stdio child is spawned with a bare exec.Command (internal/plugin/transport_stdio.go),
// so it inherits the worker's process group; a group signal would kill the plugin
// at the same instant, leaving no peer to answer worker_deregister and leaving
// the pulse behind. The worker itself catches SIGTERM
// (runWorkerMode's signal.NotifyContext), drains, sends worker_deregister, and only
// then exits. The group teardown registered by asStartWorker still runs later (the
// fixture's t.Cleanup) as the stop of last resort, so a hung worker is reaped.
func (f *asFixture) stopWorkerGracefully(t *testing.T) {
	t.Helper()
	if f.workerPID == 0 {
		return
	}
	pid := f.workerPID
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("graceful worker stop: SIGTERM pid %d: %v", pid, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, syscall.Signal(0)); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Not fatal: the fixture's own group teardown is the backstop, and the arm
	// asserts on the observable pulse, not on process bookkeeping.
	t.Logf("worker pid %d still alive 20s after SIGTERM; the fixture's group teardown will reap it", pid)
}

// asTaskNeedsDesign creates a task that starts in needs_design (the CLI flag
// that marks a task's requirement for design approval). It lives here rather
// than on e2eutil.CLIFixture so this capstone owns its helper.
func asTaskNeedsDesign(t *testing.T, f *e2eutil.CLIFixture, projectID, title string) string {
	t.Helper()
	return e2eutil.LocalID(t, f.Object(t, "tasks", "create", "--project-id", projectID, "--name", title, "--needs-design"))
}

// These legacy lifecycle assertions deliberately leave the design unstored:
// implementation entry must refuse its missing approval. Keep the same graph,
// prompts, gates and preconditions, omitting artifact contracts and per-stage
// execution settings, which pool runs cannot honor.
// Ad hoc publication would store/review a revision and change that experiment.
func asDesignLifecycleWithoutArtifacts(t *testing.T, f *asFixture) {
	t.Helper()
	path := filepath.Join(f.cli.Root, ".weft", "workflows", "default.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	original, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	declaringStages := 0
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != "states" {
			continue
		}
		for _, state := range root.Content[i+1].Content {
			name := ""
			for j := 0; j < len(state.Content); j += 2 {
				if state.Content[j].Value == "name" {
					name = state.Content[j+1].Value
				}
			}
			declared, ok := original.States[name]
			if !ok {
				t.Fatalf("fixture state %q missing from parsed workflow", name)
			}
			removed := make(map[string]bool)
			fields := state.Content[:0]
			for j := 0; j < len(state.Content); j += 2 {
				key := state.Content[j].Value
				if key == "outputs" || key == "artifact_hook" || key == "execution" {
					if removed[key] {
						t.Fatalf("duplicate %s declaration on stage %q", key, name)
					}
					removed[key] = true
					continue
				}
				fields = append(fields, state.Content[j], state.Content[j+1])
			}
			state.Content = fields
			if removed["outputs"] != removed["artifact_hook"] {
				t.Fatalf("stage %q must pair outputs with its own artifact_hook", name)
			}
			if removed["outputs"] != (len(declared.Outputs) > 0) ||
				removed["artifact_hook"] != (declared.ArtifactHook != nil) ||
				removed["execution"] != (declared.Execution != nil) {
				t.Fatalf("removed declarations do not match parsed contracts on stage %q", name)
			}
			if removed["outputs"] {
				declaringStages++
			}
		}
	}
	if declaringStages == 0 {
		t.Fatal("expected at least one paired stock artifact declaration")
	}
	encoded, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	execution, err := process.ParseProcessYAML(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for name, state := range original.States {
		state.Outputs = nil
		state.ArtifactHook = nil
		state.Execution = nil
		original.States[name] = state
	}
	if !reflect.DeepEqual(original, execution) {
		t.Fatal("no-output fixture changed another workflow contract")
	}
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
}
