//go:build unix

package capstones

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// asRedispatchWorkflow is a tier file workflow with STOCK status vocabulary and
// NO gate bindings or preconditions. Its shape is chosen so that the state the
// runner escalates AT is ALSO a usable entry under the plugin's ADR 0015
// mapping rule (see plugins/weft-local/pluginserver/bridge_workflow_start_state.go
// and its isLateNonWorkEntry):
//
//   - in_progress is the only work state, and its ONLY default continuation is
//     the NON-WORK state `escalated`, so the runner's default walk lands there;
//   - `escalated` declares `escalation_handler: escalated`, which the runner
//     checks on the state it just ENTERED (core/worker/workflow.go), so it pauses
//     the task for human review instead of walking on;
//   - `escalated -> in_progress` is deliberately the ONLY edge from the
//     escalation state, so the mapping's default continuation from it reaches a
//     WORK state before any terminal and the state is therefore a usable entry
//     rather than a "late non-work entry";
//   - `completed` (the terminal the runner targets) is kept reachable through
//     `cancelled`, which universal_transitions admits from every state — so it
//     is not an orphan, yet the runner never takes that edge.
//
// That is the cheapest honest way to reach the injection-free escalated task
// arm (e) needs: no gate provider, no SQL state injection.
const asRedispatchWorkflow = `process: {name: as-redispatch, version: "1.0", description: "AS redispatch fixture"}
initial: todo
states:
  - {name: todo, claimable: true, claim_target: claimed}
  - {name: claimed}
  - {name: in_progress, executor_action: implement}
  - {name: escalated, escalation_handler: escalated}
  - {name: completed, terminal: true, terminal_kind: success, terminal_order: 0}
  - {name: cancelled, terminal: true, terminal_kind: failure, terminal_order: 0}
transitions:
  - from: todo
    to: [claimed]
  - from: claimed
    to: [in_progress]
  - from: in_progress
    to: [escalated]
  - from: escalated
    to: [in_progress]
  - from: cancelled
    to: [completed]
universal_transitions: [cancelled]
gate_bindings: []
preconditions: []
gates: {}
`

// asRedispatchFixture builds the fixture and installs the workflow before the
// MCP session starts (startMCP is lazy, so nothing has read the file yet).
func asRedispatchFixture(t *testing.T, binary string) *asFixture {
	t.Helper()
	f := newASFixture(t, binary)
	path := filepath.Join(f.cli.Root, ".weft", "workflows", "default.yaml")
	if err := os.WriteFile(path, []byte(asRedispatchWorkflow), 0o644); err != nil {
		t.Fatalf("write as-redispatch workflow: %v", err)
	}
	return f
}

// asEscalationRow is one row of the daemon escalation store.
type asEscalationRow struct {
	ID       string
	Question string
	Metadata string
	Resolved bool
}

// asEscalatedTask runs a plain task to a state-handler escalation and returns
// the fixture, the task id and the escalation row. The fake codex is released
// as soon as it starts so the run walks in_progress -> escalated; the state
// handler is the only thing that can stop it beforehand, which is asserted.
func asEscalatedTask(t *testing.T, binary, title string) (*asFixture, string, asEscalationRow) {
	t.Helper()
	f := asRedispatchFixture(t, binary)
	p := f.cli.Project(t)
	// The task MUST live in an in_progress release scope. The scheduler frontier
	// comes from release scopes (plugins/weft-local scope_provider), and a
	// release-less task is never dispatchable by the scheduler; the taskpolicy
	// precondition additionally refuses implementation work in a "planned"
	// release (plugins/weft-local/internal/taskpolicy/release_in_progress.go).
	// The release is flipped AFTER the task is assigned to it, because the
	// plan_review gate refuses a release that has no tasks.
	releaseID := e2eutil.LocalID(t, f.cli.Object(t, "releases", "create", "--name", "as-e-releases", "--project-id", p))
	taskID := f.cli.Task(t, p, title)
	// The release's plan_review gate requires acceptance criteria and an effort
	// estimate on every plannable task (plugins/weft-local/internal/gates/plan/
	// completeness.go). Set them through the CLI's generic field update — this is
	// task METADATA, not injected workflow/queue state.
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields",
		`{"acceptance_criteria":"the task reaches the escalated state handler","estimated_hours":1}`)
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields", `{"release_id":"`+releaseID+`"}`)
	f.cli.Run(t, "releases", "update", "--release-id", releaseID, "--status", "in_progress")
	if got := asReleaseIDOf(t, f, taskID); got != releaseID {
		t.Fatalf("instrument: task release scope=%q want %q", got, releaseID)
	}
	if result := f.enqueue(t, map[string]any{"task_id": taskID}); result.IsError {
		t.Fatalf("enqueue must be admitted; refused: %s", result.Content[0].Text)
	}
	f.startWorker(t)
	f.releaseEngine(t)
	f.waitQueueTerminal(t, taskID, 60*time.Second)
	if got := f.taskStatus(t, taskID); got != "escalated" {
		t.Fatalf("instrument: task status=%q want escalated", got)
	}
	// The engine is expected to have run exactly once (the implement stage).
	if lines := f.execLines(t); !asHasLine(lines, "start "+taskID) {
		t.Fatalf("instrument: engine never ran; exec log=%v", lines)
	}
	esc := asOpenDaemonDB(t, f)
	return f, taskID, asWaitEscalations(t, esc, taskID, 1)[0]
}

// asOpenDaemonDB opens <root>/.weft/daemon.db through the pinned opener.
func asOpenDaemonDB(t *testing.T, f *asFixture) *sql.DB {
	t.Helper()
	return e2eutil.OpenCapstoneDB(t, filepath.Join(f.cli.Root, ".weft", "daemon.db"))
}

// asWaitEscalations polls the escalation store until exactly want rows exist.
func asWaitEscalations(t *testing.T, db *sql.DB, taskID string, want int) []asEscalationRow {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var last []asEscalationRow
	for time.Now().Before(deadline) {
		rows, err := db.Query(`SELECT id, question, metadata_json FROM `+e2eutil.EscalationHistoryTable+` WHERE task_id=? ORDER BY created_at ASC, rowid ASC`, taskID)
		if err == nil {
			var found []asEscalationRow
			for rows.Next() {
				var row asEscalationRow
				if err = rows.Scan(&row.ID, &row.Question, &row.Metadata); err != nil {
					break
				}
				found = append(found, row)
			}
			if err == nil {
				err = rows.Err()
			}
			_ = rows.Close()
			if err == nil {
				last = found
				if len(found) == want {
					return found
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("escalation rows for %s=%d want %d; last=%+v", taskID, len(last), want, last)
	return nil
}

// asLatestQueueRow returns the newest task_queue row for a task: its status, its
// workflow.process_name and its workflow.start_state (decoded from task_spec).
func asLatestQueueRow(t *testing.T, f *asFixture, taskID string) (status, process, startState string) {
	t.Helper()
	var spec []byte
	err := f.db.QueryRow(`SELECT status, task_spec FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&status, &spec)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ""
	}
	if err != nil {
		t.Fatalf("latest queue row: %v", err)
	}
	var envelope struct {
		Workflow struct {
			ProcessName string `json:"process_name"`
			StartState  string `json:"start_state"`
		} `json:"workflow"`
	}
	if err := json.Unmarshal(spec, &envelope); err != nil {
		t.Fatalf("task_spec envelope: %v raw=%s", err, spec)
	}
	return status, envelope.Workflow.ProcessName, envelope.Workflow.StartState
}

// asRedispatchStartState is arm (e): redispatch re-applies the plugin's
// start-state ask.
//
// EXPECTED NON-DISCRIMINATING. The AS arm (e) PR (#1270) was TEST-ONLY upstream:
// it added an integration guard at the redispatch call site. No production
// behaviour changed, so a pre-AS merge-base binary is expected to pass this
// subtest identically. It is still worth running: it is the end-to-end proof
// that the ask is re-applied rather than carried from the first enqueue.
//
// EXPECTATION, computed rather than copied (ADR 0015 rule 1 and the documented
// rule in plugins/weft-local/pluginserver/bridge_workflow_start_state.go):
// a non-empty `recorded_state` (= the escalation row's metadata_json
// "workflow_state") that names a declared state WINS over the task status.
// The escalation's recorded state is the state the runner escalated FROM (the
// initiated/entered work state), which the subtest derives from the daemon
// escalation metadata itself, and re-derives the answer from the state's OWN
// escalation_handler declaration in the workflow file this test wrote — never
// from the value the product printed.
func asRedispatchStartState(t *testing.T, binary string) {
	t.Helper()
	f, taskID, esc := asEscalatedTask(t, binary, "as e")
	t.Logf("escalation row: id=%s question=%s metadata=%s", esc.ID, esc.Question, esc.Metadata)

	var metadata map[string]string
	if err := json.Unmarshal([]byte(esc.Metadata), &metadata); err != nil {
		t.Fatalf("escalation metadata: %v raw=%s", err, esc.Metadata)
	}
	recorded := metadata["workflow_state"]
	if recorded == "" {
		t.Fatalf("escalation metadata carries no workflow_state; metadata=%s", esc.Metadata)
	}
	// Derived expectation from the WORKFLOW FILE THIS TEST WROTE (the declaration
	// is the source of truth, not the observation).
	wantHandler, declared := asEscalationHandlerOf(t, asRedispatchWorkflow, recorded)
	if !declared {
		t.Fatalf("instrument: escalation recorded state %q is not declared by the fixture workflow", recorded)
	}
	if wantHandler != metadata["escalation_handler"] {
		t.Fatalf("instrument: recorded handler %q != declared handler %q for state %q", metadata["escalation_handler"], wantHandler, recorded)
	}
	// ADR 0015 rule 1: recorded_state wins when it names a state, and the
	// expected start_state IS that state name — computed here from the row.
	wantStart := recorded

	// Model a live liveness answer while no worker consumes the queue: this
	// arm inspects the redispatched row and claim before any worker can take it.
	// Arm m is the real live-worker positive; arm n proves real deregistration.
	// Seed only after graceful shutdown and group teardown, since deregistration
	// can clear the worker's pulse and must not erase our synthetic input.
	f.stopWorkerGracefully(t)
	f.stopWorker(t)
	asEstablishRedispatchLiveness(t, f)
	// Start a fresh MCP session for redispatch after the escalating run and
	// worker teardown; the first session served the original enqueue.
	f.restartMCP(t)

	resp := f.startMCP(t).TryCallTool("daemon", map[string]any{"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex"})
	if resp.Error != nil {
		t.Fatalf("redispatch JSON-RPC error: %s", string(resp.Error))
	}
	result := e2eutil.ParseToolResult(t, resp.Result)
	if result.IsError {
		t.Fatalf("redispatch refused: %s", result.Content[0].Text)
	}
	object := e2eutil.ToolObject(t, resp.Result)
	if got := object["status"]; got != "redispatched" {
		t.Fatalf("redispatch status=%v want redispatched; raw=%s", got, resp.Result)
	}
	// The tool's own answer must already agree with the derived expectation.
	if got := object["workflow_state"]; got != wantStart {
		t.Errorf("redispatch reported workflow_state=%v want %q (derived from the escalation's recorded_state=%q)", got, wantStart, recorded)
	}
	if got := object["workflow"]; got != "as-redispatch" {
		t.Errorf("redispatch reported workflow=%v want as-redispatch", got)
	}

	status, process, startState := asLatestQueueRow(t, f, taskID)
	t.Logf("new queue row: status=%s process=%s start_state=%s", status, process, startState)
	if startState != wantStart {
		t.Errorf("new queue row start_state=%q want %q (recorded_state=%q wins per ADR 0015)", startState, wantStart, recorded)
	}
	if process != "as-redispatch" {
		t.Errorf("new queue row process_name=%q want the task's resolved process as-redispatch", process)
	}
	if got := f.taskStatus(t, taskID); got != "in_progress" {
		t.Errorf("task status=%q want in_progress after redispatch", got)
	}
	if got := f.claim(t, taskID); got != "daemon:redispatch" {
		t.Errorf("task claimed_by=%q want the redispatch sentinel daemon:redispatch", got)
	}
}

// asEscalationHandlerOf parses the fixture workflow text and returns the
// declared escalation_handler for state name.
func asEscalationHandlerOf(t *testing.T, workflow, name string) (string, bool) {
	t.Helper()
	for _, line := range strings.Split(workflow, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- {name: "+name+",") && line != "- {name: "+name+"}" {
			continue
		}
		if i := strings.Index(line, "escalation_handler: "); i >= 0 {
			rest := line[i+len("escalation_handler: "):]
			if j := strings.IndexAny(rest, ",}"); j >= 0 {
				rest = rest[:j]
			}
			return strings.TrimSpace(rest), true
		}
		return "", true
	}
	return "", false
}

// asStopProcessGroup stops a directly-started child AND every descendant that
// inherited its process group, then returns only once none of them remains.
//
// Rationale: `syscall.SysProcAttr{Setpgid: true}` at Start puts the child in a
// new group; killing only the direct process (exec's default) reparents the
// grandchildren — here the weft-local plugin child the scheduler spawns and the
// fake codex it runs — which keep writing into the fixture root. That is what
// made t.TempDir's RemoveAll fail with "directory not empty" under load.
// Descendants that escape the group (setsid) are not covered; the caller logs
// when the group outlives the bounded wait instead of pretending it is clean.
//
// The caller must register this via t.Cleanup so it runs BEFORE the fixture
// root's RemoveAll (t.Cleanup is LIFO and t.TempDir registers its own cleanup).
func asStopProcessGroup(t *testing.T, cmd *exec.Cmd, exited <-chan struct{}, _ string, label string) {
	t.Helper()
	pgid := cmd.Process.Pid

	signalGroup := func(sig syscall.Signal) {
		// Negative PID addresses the group created by Setpgid. ESRCH means the
		// group is already gone, which is success here, not an error.
		if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Logf("%s: signal group %d with %v: %v", label, pgid, sig, err)
		}
	}

	// exited is CLOSED (not sent on) when the child is reaped, so this read
	// cannot block even if a readiness loop already observed the exit.
	signalGroup(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		signalGroup(syscall.SIGKILL)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Logf("%s: direct child %d not reaped after SIGKILL", label, pgid)
		}
	}

	// The direct child is reaped; the group may still hold a surviving
	// descendant (a child can outlive its parent's SIGTERM). Give it a short
	// grace, then SIGKILL the group, and wait (bounded) until it is empty so no
	// writer can race the fixture root's removal.
	groupEmpty := func(within time.Duration) bool {
		deadline := time.Now().Add(within)
		for {
			if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
				return true
			}
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if groupEmpty(time.Second) {
		// Stopped cleanly: UNRECORD the group so a later timeout-kill watchdog
		// does not reap a recycled pgid belonging to another process.
		e2eutil.UnrecordDaemonGroup(pgid)
		return
	}
	signalGroup(syscall.SIGKILL)
	if !groupEmpty(10 * time.Second) {
		t.Errorf("%s: process group %d still has members after SIGKILL; fixture root removal may race them", label, pgid)
		return
	}
	e2eutil.UnrecordDaemonGroup(pgid)
}

// asSchedulerStart starts `weft scheduler start` on the SELECTED binary with the
// fixture env and returns a stop func. Readiness is the daemon PID file the
// command writes before it starts dispatching (internal/cli/daemon_scheduler.go
// runSchedulerMode) — a file, not a sleep.
//
// The scheduler is started in its OWN process group (Setpgid) so its stop can
// take down the plugin child and any engine it spawned, not just the direct
// process; see asStopProcessGroup.
func asSchedulerStart(t *testing.T, f *asFixture) func() {
	t.Helper()
	// exec.Command, not CommandContext: a context cancel would SIGKILL only the
	// leader before the group gets its graceful SIGTERM.
	cmd := exec.Command(f.binary, "scheduler", "start", "--silent") // #nosec G204 -- test-selected binary in an isolated root.
	cmd.Dir, cmd.Env = f.cli.Root, f.cli.Env
	// Plugin stderr is forwarded by the host at DEBUG, after transport redaction.
	cmd.Env = e2eutil.SetEnv(cmd.Env, "WEFT_LOG_LEVEL", "DEBUG")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderrPath := filepath.Join(f.cli.Root, "scheduler-stderr.log")
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	e2eutil.RecordDaemonGroup(cmd.Process.Pid)
	exited := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(exited) }()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			asStopProcessGroup(t, cmd, exited, stderrPath, "scheduler")
			if data, err := os.ReadFile(stderrPath); err == nil && len(data) > 0 {
				if t.Failed() {
					t.Logf("scheduler stderr (including plugin diagnostics):\n%s", data)
				} else {
					t.Logf("scheduler stderr tail: %s", asTail(string(data), 20))
				}
			}
		})
	}
	t.Cleanup(stop)

	pidPath := filepath.Join(f.cli.Root, ".weft", "daemon.pid")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidPath); err == nil {
			return stop
		}
		select {
		case <-exited:
			t.Fatalf("scheduler exited before writing its PID file: %v; stderr=%s", waitErr, stderrPath)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; stderr=%s", pidPath, stderrPath)
	return stop
}

func asTail(s string, n int) string {
	lines := asNonEmptyLines(s)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// asSchedulerSkipsRedispatched proves the producer ignores an already admitted
// redispatch while admitting an ordinary todo control in the same frontier.
// No worker consumes either pending row here; the transfer receipt is the positive
// activity witness. Arm m supplies the separate live-worker execution control.
func asSchedulerSkipsRedispatched(t *testing.T, binary string) {
	t.Helper()
	f, taskID, _ := asEscalatedTask(t, binary, "as i")
	// Model a live liveness answer while no worker consumes the queue, so this
	// arm can isolate the scheduler's behavior. Arm m is the real live-worker
	// positive; arm n proves real deregistration. Seed after both stop paths so
	// clean deregistration cannot erase the synthetic pulse before admission.
	f.stopWorkerGracefully(t)
	f.stopWorker(t)
	asEstablishRedispatchLiveness(t, f)
	f.restartMCP(t)
	f.enqueueRedispatch(t, taskID, "gpt-5")

	// The redispatch's own queue row is the worker path's; the scheduler must
	// not add to or claim it. Snapshot before the scheduler runs. HISTORY MATTERS:
	// the escalated run ALREADY claimed the task (worker-...) and already ran the
	// engine, so the negative assertions below compare against this baseline
	// instead of reading a pre-existing row as scheduler activity.
	beforeStatus, _, beforeStart := asLatestQueueRow(t, f, taskID)
	beforeRuns := asExecRunsFor(t, f, taskID)
	beforeLogRows := asStatusLogCount(t, f, taskID)
	beforeMaxRowid := asStatusLogMaxRowid(t, f, taskID)
	if got := f.claim(t, taskID); got != "daemon:redispatch" {
		t.Fatalf("instrument: pre-scheduler claim=%q want daemon:redispatch", got)
	}

	// Create eligible, unadmitted work: an MCP enqueue here would create a
	// foreign pool hold that the producer must correctly skip.
	releaseID := asReleaseIDOf(t, f, taskID)
	control := asTaskInRelease(t, &f.cli, asProjectIDOf(t, f, taskID), releaseID, "as i control")
	// Scheduler admission is pool-only; workflow execution belongs to a worker.
	asWriteSchedulerDaemonConfig(t, f, "30s")

	// The pending queue row the scheduler must sigh: NOW start the scheduler.
	stop := asSchedulerStart(t, f)
	defer stop()

	// A durable transfer for the control proves the producer completed admission,
	// without consuming or modifying the already admitted redispatch.
	deadline := time.Now().Add(40 * time.Second)
	schedulerRan := false
	for time.Now().Before(deadline) {
		if asSchedulerTransferred(t, f, control) {
			schedulerRan = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !schedulerRan {
		t.Fatalf("the scheduler never reached the queue: control status=%q queue=%q exec=%v",
			f.taskStatus(t, control), asQueueStatusOf(t, f, control), f.execLines(t))
	}
	t.Logf("scheduler activity observed: task=%s control=%s control status=%s claim=%q exec=%v",
		taskID, control, f.taskStatus(t, control), f.claim(t, control), f.execLines(t))
	t.Logf("baseline for %s: runs=%d logRows=%d maxRowid=%d", taskID, beforeRuns, beforeLogRows, beforeMaxRowid)

	// NEGATIVE, read only now.
	afterStatus, afterProcess, afterStart := asLatestQueueRow(t, f, taskID)
	if got := f.taskStatus(t, taskID); got != "in_progress" {
		t.Errorf("redispatched task status=%q want in_progress (unchanged by the scheduler)", got)
	}
	if got := f.claim(t, taskID); got != "daemon:redispatch" {
		t.Errorf("redispatched task claim=%q want daemon:redispatch (no scheduler claim)", got)
	}
	if got := asNewClaimsSince(t, f, taskID, beforeMaxRowid); len(got) != 0 {
		t.Errorf("redispatched task status log gained claim rows from the scheduler: %v; want none", got)
	}
	if got := asStatusLogCount(t, f, taskID); got != beforeLogRows {
		t.Errorf("redispatched task status log grew by %d rows under the scheduler; want 0 (rows=%v)", got-beforeLogRows, f.transitions(t, taskID))
	}
	if got := asExecRunsFor(t, f, taskID); got != beforeRuns {
		t.Errorf("the redispatched task's engine ran %d more times under the scheduler; want 0", got-beforeRuns)
	}
	if afterStatus != beforeStatus || afterProcess != "as-redispatch" || afterStart != beforeStart {
		t.Errorf("redispatched queue row changed under the scheduler: before=(%q,%q) after=(%q,%s,%q)",
			beforeStatus, beforeStart, afterStatus, afterProcess, afterStart)
	}
}

// asExecRunsFor counts engine start lines for a task id. It is a BASELINE
// quantity: the escalated run already produced one, so the scheduler negative
// compares counts rather than testing for absence.
func asExecRunsFor(t *testing.T, f *asFixture, taskID string) int {
	t.Helper()
	n := 0
	for _, line := range f.execLines(t) {
		if strings.HasPrefix(line, "start ") && strings.HasSuffix(line, " "+taskID) {
			n++
		}
	}
	return n
}

// asStatusLogCount counts the task's status-log rows (a baseline quantity, for
// the same reason as asExecRunsFor).
func asStatusLogCount(t *testing.T, f *asFixture, taskID string) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM task_status_log WHERE task_id=?`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// enqueueRedispatch drives daemon action=redispatch on a fresh MCP session
// (started after daemon.db exists) and requires success.
func (f *asFixture) enqueueRedispatch(t *testing.T, taskID, model string) {
	t.Helper()
	f.restartMCP(t)
	resp := f.startMCP(t).TryCallTool("daemon", map[string]any{"action": "redispatch", "task_id": taskID, "model": model, "executor": "codex"})
	if resp.Error != nil {
		t.Fatalf("redispatch JSON-RPC error: %s", string(resp.Error))
	}
	result := e2eutil.ParseToolResult(t, resp.Result)
	if result.IsError {
		t.Fatalf("redispatch refused: %s", result.Content[0].Text)
	}
}

// asProjectIDOf reads the task's project id.
func asProjectIDOf(t *testing.T, f *asFixture, taskID string) string {
	t.Helper()
	var id string
	if err := f.db.QueryRow(`SELECT project_id FROM tasks WHERE id=?`, taskID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// asReleaseIDOf reads the task's release scope id ("" when the task carries no
// release: a release-less task has no scheduler scope and can never be on the
// frontier, which the subtest must therefore reject explicitly).
func asReleaseIDOf(t *testing.T, f *asFixture, taskID string) string {
	t.Helper()
	var id sql.NullString
	if err := f.db.QueryRow(`SELECT release_id FROM tasks WHERE id=?`, taskID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if !id.Valid || id.String == "" {
		t.Fatalf("instrument: task %s has no release scope; a release-less task is never on the scheduler frontier (docs/architecture/e2e-capstones.md)", taskID)
	}
	return id.String
}

// asWriteSchedulerDaemonConfig sets producer capacity and the run's timeout.
// The executor model supplies the native-session setting required on ordinary
// pool runs too (ADR 0022). Workflow gates and the run budget come from dispatch.
func asWriteSchedulerDaemonConfig(t *testing.T, f *asFixture, timeout string) {
	t.Helper()
	cfg := fmt.Sprintf(`max_concurrent: 1
dispatch_interval: 200ms
session_timeout: 10m
execution_timeout: %s
drain_timeout: 10s
executors:
  - name: codex
    adapter: codex
    model: gpt-5
    max_concurrent: 1
`, timeout)
	e2eutil.WriteDaemonConfig(t, f.cli.Root, e2eutil.WithFixtureExecutorEnv(t, cfg, "AS_ENGINE_EXEC_LOG", "AS_ENGINE_RELEASE", "AS_ENGINE_ROOT", "AS_ENGINE_VERIFICATION_WORKFLOW"))
}

// asQueueStatusOf reads a task's queue status ("" when absent).
func asQueueStatusOf(t *testing.T, f *asFixture, taskID string) string {
	t.Helper()
	var status string
	err := f.db.QueryRow(`SELECT status FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("queue status: %v", err)
	}
	return status
}

// asNewClaimsSince returns the changed_by values of claim rows for the task with
// rowid greater than floor.
func asNewClaimsSince(t *testing.T, f *asFixture, taskID string, floor int64) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT rowid, changed_by, reason FROM task_status_log WHERE task_id=? AND rowid>? ORDER BY rowid ASC`, taskID, floor)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var rowid int64
		var by, reason string
		if err := rows.Scan(&rowid, &by, &reason); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(reason), "claim") && by != "daemon:redispatch" {
			out = append(out, by)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// asStatusLogMaxRowid returns the largest rowid in the task's status log (0 when
// the log is empty).
func asStatusLogMaxRowid(t *testing.T, f *asFixture, taskID string) int64 {
	t.Helper()
	var rowid sql.NullInt64
	if err := f.db.QueryRow(`SELECT max(rowid) FROM task_status_log WHERE task_id=?`, taskID).Scan(&rowid); err != nil {
		t.Fatal(err)
	}
	if !rowid.Valid {
		return 0
	}
	return rowid.Int64
}

// asCleanShutdownDeregisters is arm (n) for the AC: "a clean worker shutdown
// (drain complete) records the worker as gone ... a crash still relies on the
// threshold". Arm (l) deliberately did NOT claim this: it modelled a project with
// NO consumer by DELETING the row as an instrument, and left "a worker that is
// STOPPED and leaves a fresh row" as an explicit follow-up, because nothing
// deregistered on shutdown. This arm is that follow-up, end to end and with no
// instrument on the write path: a REAL `weft worker start` registers, pulses,
// and is stopped CLEANLY (SIGTERM to the worker PID only, as `weft worker stop`
// does, via stopWorkerGracefully), and the pulse must be GONE without waiting for the 10m staleness
// threshold — with a redispatch then refused, naming the missing consumer.
//
// The assertion is a DELTA on a live row, not "no row ever existed": the row is
// proven present (and attributed to the running worker) BEFORE the stop, so a
// missing row afterwards cannot be the vacuous "this fixture never had a pulse".
// A CRASH is covered by the threshold instead — that half is arm (l)'s and is not
// re-tested here, because a crash cannot run any shutdown code by definition.
func asCleanShutdownDeregisters(t *testing.T, binary string) {
	t.Helper()
	// The fixture runs a worker to reach escalated and the worker stays UP (its
	// stop is only registered as a t.Cleanup), so the pulse belongs to a live
	// process when this arm starts.
	f, taskID, _ := asEscalatedTask(t, binary, "as n")
	projectRoot := f.cli.Root

	liveWorker := asLivenessWorker(t, f, projectRoot)
	if liveWorker == "" {
		t.Fatalf("instrument: no worker_liveness row for %s while the worker is running", projectRoot)
	}
	t.Logf("worker %s is live and pulsing for %s; stopping it cleanly", liveWorker, projectRoot)

	// CLEAN stop. SIGTERM is sent to the worker PID only (stopWorkerGracefully),
	// NOT the process group: the plugin stdio child inherits the worker's group,
	// so a group signal would kill the peer that has to answer
	// worker_deregister. core/worker reaches its lifecycle's Close only at "drain
	// complete", after the heartbeat goroutine is stopped and waited for, and the
	// host's pluginWorkerBackend.Close sends worker_deregister — so the plugin
	// clears the pulse synchronously before the worker process exits.
	f.stopWorkerGracefully(t)

	// Gone IMMEDIATELY (bounded poll, not an instantaneous read): the whole point
	// is that a stopped worker stops counting as a consumer without waiting out
	// DispatchConsumerStaleAfter (10m), which no test could wait for.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && asHasLivenessRowFor(t, f, projectRoot) {
		time.Sleep(25 * time.Millisecond)
	}
	if row := asLivenessRow(t, f); row != "" {
		t.Fatalf("a cleanly stopped worker still has a worker_liveness row (%q); a clean shutdown must deregister it rather than leaving it to age out under the 10m threshold", row)
	}

	// And the cleanup is OBSERVABLE where it matters: the same redispatch arm (l)
	// refuses for a project with no consumer must now refuse here too, naming the
	// missing consumer, with the task left exactly as it was.
	f.restartMCP(t)
	resp := f.startMCP(t).TryCallTool("daemon", map[string]any{
		"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex",
	})
	if resp.Error != nil {
		t.Fatalf("redispatch JSON-RPC error: %s", string(resp.Error))
	}
	result := e2eutil.ParseToolResult(t, resp.Result)
	if !result.IsError {
		t.Fatalf("redispatch after a clean worker shutdown was ACCEPTED; the stopped worker must stop counting as a consumer: %+v", result)
	}
	text := result.Content[0].Text
	t.Logf("REFUSAL TEXT (n/clean-shutdown): %s", text)
	for _, want := range []string{
		"no worker daemon is draining the task queue",
		"start a worker daemon",
		"daemon provider weft-local",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal text missing %q; text=%s", want, text)
		}
	}
	if got := f.taskStatus(t, taskID); got != "escalated" {
		t.Errorf("refused redispatch after clean shutdown changed task status: got %q want escalated", got)
	}
	if got := f.claim(t, taskID); got != "" {
		t.Errorf("refused redispatch after clean shutdown left a claim on the task: %q", got)
	}
}

// asLivenessWorker returns the worker_id of the worker_liveness row for the
// project root, or "" when no row exists. It is the attribution primitive arm n
// needs: "a row exists" is not enough, the row must belong to the worker that is
// about to be stopped.
func asLivenessWorker(t *testing.T, f *asFixture, projectRoot string) string {
	t.Helper()
	var worker string
	err := f.db.QueryRow(`SELECT worker_id FROM worker_liveness WHERE project_root=?`, projectRoot).Scan(&worker)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("worker_liveness read for %s: %v", projectRoot, err)
	}
	return worker
}

// asSchedulerOnlyRedispatchRefused is the AC1 capstone arm: with NO worker
// draining the task queue, a redispatch must be REFUSED up front, naming the
// missing consumer, with the task left exactly as it was — still escalated and
// unclaimed, and with NO queue row. This is the scheduler-only-strand regression
// at the product boundary: the old behavior reported success and left the task
// in_progress under the daemon:redispatch sentinel while the scheduler (which
// never adopts a redispatch claim) never ran it.
//
// SCOPE (honest limitation). The guard refuses on ABSENCE of a live pulse, and
// the staleness threshold is deliberately conservative (10m, R5): a worker that
// pulsed and then died WITHIN the window is still counted as present, so it is
// not covered here. The arm therefore models a project with NO live consumer at
// all — the row is removed, and the comment marks that as an instrument. A
// worker whose pulse AGES OUT must wait the threshold (not testable in a
// capstone); a worker that is STOPPED and leaves a fresh row was a separate
// follow-up — arm (n), asCleanShutdownDeregisters, now covers it, because a
// clean shutdown sends worker_deregister and clears the pulse.
//
// The refusal must be RATIONAL, not coincidental: the arm asserts the
// reconciliation query the guard performs (no worker_liveness row for the
// project) and re-runs the same redispatch AFTER inserting a fresh liveness
// pulse, so a live liveness answer is the ONLY thing that flips success.
func asSchedulerOnlyRedispatchRefused(t *testing.T, binary string) {
	t.Helper()
	// The escalated fixture leaves its worker running. Witness its genuine
	// pulse before stopping it, then remove any residual pulse as an instrument.
	f, taskID, _ := asEscalatedTask(t, binary, "as l")
	projectRoot := f.cli.Root

	// The worker is still live here: this genuine pulse proves the fixture was
	// live and that this project root is the key both sides use. Do not depend
	// on the pulse surviving shutdown; arm n proves clean shutdown clears it.
	if row := asLivenessRow(t, f); !strings.HasPrefix(row, projectRoot+"\t") {
		t.Fatalf("instrument: no worker_liveness row for project root %q after the escalating run; got %q", projectRoot, row)
	}
	// Stop and reap before deletion so neither a heartbeat nor a queue consumer
	// can race the absence assertion or the seeded positive below.
	f.stopWorkerGracefully(t)
	f.stopWorker(t)
	asDeleteLiveness(t, f, projectRoot)
	if row := asLivenessRow(t, f); row != "" {
		t.Fatalf("instrument: liveness row survived deletion: %q", row)
	}

	resp := f.startMCP(t).TryCallTool("daemon", map[string]any{
		"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex",
	})
	if resp.Error != nil {
		t.Fatalf("redispatch JSON-RPC error: %s", string(resp.Error))
	}
	result := e2eutil.ParseToolResult(t, resp.Result)
	if !result.IsError {
		t.Fatalf("redispatch with no live consumer was ACCEPTED (the strand bug); result=%+v", result)
	}
	text := result.Content[0].Text
	t.Logf("REFUSAL TEXT (l/no-consumer): %s", text)
	for _, want := range []string{
		"no worker daemon is draining the task queue",
		"start a worker daemon",
		// The reason must name the PROVIDER, not just the condition: a
		// provider that cannot answer worker_liveness refuses every redispatch
		// (fail closed, no capability exemption), and an operator needs to know
		// WHICH provider that was. The manifest name is plugins/weft-local/plugin.yaml's
		// `name: weft-local`.
		"daemon provider weft-local",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal text missing %q; text=%s", want, text)
		}
	}

	// The refusal must not have touched the task: still escalated, still
	// unclaimed, and no NEW queue row. The escalating run itself leaves a queue
	// row for the task, so the assertion is a DELTA, not a zero count.
	before := f.queueCount(t, taskID)
	if got := f.taskStatus(t, taskID); got != "escalated" {
		t.Errorf("refused redispatch changed task status: got %q want escalated", got)
	}
	if got := f.claim(t, taskID); got != "" {
		t.Errorf("refused redispatch left a claim on the task: %q", got)
	}
	if n := f.queueCount(t, taskID); n != before {
		t.Errorf("refused redispatch changed the queue row count: got %d want %d (unchanged)", n, before)
	}

	// Prove the refusal was ABOUT liveness: with a fresh pulse the same
	// redispatch succeeds, which also pins the project-root key both sides agree
	// on (the guard reads exactly the key the writer wrote).
	asInsertFreshLiveness(t, f, projectRoot)
	f.restartMCP(t)
	resp2 := f.startMCP(t).TryCallTool("daemon", map[string]any{
		"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex",
	})
	if resp2.Error != nil {
		t.Fatalf("redispatch (with live pulse) JSON-RPC error: %s", string(resp2.Error))
	}
	result2 := e2eutil.ParseToolResult(t, resp2.Result)
	if result2.IsError {
		t.Fatalf("redispatch with a fresh liveness pulse was refused: %s", result2.Content[0].Text)
	}
	if n := f.queueCount(t, taskID); n != before+1 {
		t.Errorf("redispatch with a live consumer changed the queue row count to %d; want exactly %d (one new row)", n, before+1)
	}
}

// asSchedulerAndWorkerDoubleDispatchOnce is arm (m) for AC3: "no double dispatch
// when both daemon modes run" — and, at the same time, the POSITIVE half of the
// pair whose negative is arm (l). Arm (i) proves a scheduler alone never adopts
// a redispatched task; arm (l) proves a redispatch with NO consumer is refused.
// THIS arm proves the two together: with a scheduler AND a worker on the same
// project, the redispatch is ACCEPTED (the worker pulses), and the reopened task
// is run by the WORKER exactly once and never by the scheduler.
//
// The exactly-once claim rests on three independent records, not on a single
// counter: the fake engine's invocation log, the task's status log, and the
// assertion that the redispatched row was never leased. That covers HEAD-TO-HEAD
// double dispatch, which is what AC3 names. It does NOT cover a duplex
// INTERLEAVING (the worker finishing and the scheduler's frontier later seeing
// an ordinary todo row) — the mechanism there is arm (i)'s: the scheduler
// excludes the redispatch claim on two grounds (status and LeaseHeld).
func asSchedulerAndWorkerDoubleDispatchOnce(t *testing.T, binary string) {
	t.Helper()
	f, taskID, _ := asEscalatedTask(t, binary, "as m")
	// The escalated run blocked in the engine until the release file existed, so
	// the engine stops blocking after the FIRST run. Re-arm the block before the
	// redispatch, so the redispatched run is held IN FLIGHT for the whole test:
	// "exactly once" then means "it is running right now and has not run twice",
	// not "it finished before we looked".
	f.reBlockEngines(t)

	// ARM i'S DISCIPLINE, INVERTED: the worker KEEPS RUNNING in arm m, so the
	// redispatch must be ACCEPTED — the worker is live and pulses. That is the
	// difference from arm l, where the pulse row was deleted to model a project
	// with no consumer at all. The worker was started by asEscalatedTask and is
	// still up, so the liveness row it wrote is still fresh (and the worker will
	// refresh it on every heartbeat, because the pulse write is on the heartbeat,
	// not on task execution — D3).
	f.restartMCP(t)
	resp := f.startMCP(t).TryCallTool("daemon", map[string]any{
		"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex",
	})
	if resp.Error != nil {
		t.Fatalf("redispatch JSON-RPC error: %s", string(resp.Error))
	}
	result := e2eutil.ParseToolResult(t, resp.Result)
	if result.IsError {
		t.Fatalf("redispatch with a live worker was REFUSED; the guard must admit it: %s", result.Content[0].Text)
	}
	// Open, read and apply: retain the durable reopen actor check while allowing only exact worker adoption.
	assertASReceiptRedispatchClaim(t, f, taskID, result.Content[0].Text)

	baselineRuns := asExecRunsFor(t, f, taskID)
	baselineMaxRowid := asStatusLogMaxRowid(t, f, taskID)

	// STEP 1 — the WORKER must adopt the redispatched task while it is the ONLY
	// queue candidate. Ordering matters: the worker runs a single slot
	// (max_concurrent 1), so if the control were enqueued first the worker would
	// lease the CONTROL and sit blocked in it, and the redispatched row would
	// wait forever — which is what the first version of this arm measured.
	deadline := time.Now().Add(40 * time.Second)
	adopted := false
	for time.Now().Before(deadline) {
		if asExecRunsFor(t, f, taskID) > baselineRuns {
			adopted = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !adopted {
		t.Fatalf("the worker never ran the redispatched task: runs=%d want >%d; claim=%q status=%q exec=%v",
			asExecRunsFor(t, f, taskID), baselineRuns, f.claim(t, taskID), f.taskStatus(t, taskID), f.execLines(t))
	}
	workerID := f.claim(t, taskID)
	if workerID == "daemon:redispatch" || workerID == "" {
		t.Fatalf("redispatched task claim=%q; want a worker identity (the sentinel means the worker never adopted it)", workerID)
	}
	t.Logf("worker adopted task %s (claim=%s); its engine is now blocked in flight", taskID, workerID)

	// STEP 2 — eligible, unadmitted control work proves producer admission while
	// the worker is already occupied by the redispatch.
	releaseID := asReleaseIDOf(t, f, taskID)
	control := asTaskInRelease(t, &f.cli, asProjectIDOf(t, f, taskID), releaseID, "as m control")
	// The durable scheduler transfer is the activity witness, exactly as arm i.
	asWriteSchedulerDaemonConfig(t, f, "30s")
	stopScheduler := asSchedulerStart(t, f)
	defer stopScheduler()

	// Wait for the scheduler to reach the queue (control evidence), while the
	// redispatched engine stays blocked.
	schedulerRan := false
	for time.Now().Before(deadline) {
		if asSchedulerTransferred(t, f, control) {
			schedulerRan = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !schedulerRan {
		t.Fatalf("the scheduler never reached the queue: control status=%q queue=%q exec=%v",
			f.taskStatus(t, control), asQueueStatusOf(t, f, control), f.execLines(t))
	}

	// EDIT-PROOF: prove the guard's own input was live, right where the admission
	// decision was made. The worker's heartbeat keeps this row fresh even though
	// its engine is blocked, which is the D3 property observed end-to-end.
	if !asHasLivenessRowFor(t, f, f.cli.Root) {
		t.Fatalf("instrument: no worker_liveness row for %s after redispatch", f.cli.Root)
	}

	// Settle: long enough (6s vs the scheduler's 200ms dispatch interval) for a
	// second dispatch to have landed had it been possible. The task's engine is
	// still BLOCKED through this whole window, which is the strongest form of
	// "durably in flight".
	const settle = 6 * time.Second
	t.Logf("settling %s with task %s blocked in flight (claim=%s, control=%s)", settle, taskID, workerID, control)
	time.Sleep(settle)

	// EXACTLY ONCE, inverted: arm i asserts the count is UNCHANGED; this arm
	// asserts it advanced by exactly one and has not advanced again — a blocked
	// engine is the guard against a second dispatch, since a second one would log
	// a second `start`.
	if got := asExecRunsFor(t, f, taskID) - baselineRuns; got != 1 {
		t.Errorf("redispatched task's engine ran %d times with both daemons live; want exactly 1 (exec=%v)", got, f.execLines(t))
	}
	// Scheduler-vs-worker attribution, scoped by agent NAME and rowid: the
	// escalated run already logged a worker claim, so a floor-0 scan would misread
	// history as scheduler activity. The scheduler stamps its claims with the bare
	// agent id "daemon" (schedulerAgentID,
	// plugins/weft-local/pluginserver/bridge_daemon_scheduler.go:87), which is
	// exactly what this asks for and what a worker identity never is.
	if got := asAgentClaimsSince(t, f, taskID, baselineMaxRowid, "daemon"); len(got) != 0 {
		t.Errorf("the SCHEDULER (agent \"daemon\") claimed the redispatched task: %v; want the worker only", got)
	}
	// The redispatched row was LEASED, and by the worker: the local lease path
	// stamps leased_by and status='leased', so this is the direct evidence that the
	// task was taken by the worker rather than left pending for the scheduler. A
	// surviving 'pending' row would mean nobody took it.
	status, leasedBy, pending := asQueueRowsFor(t, f, taskID)
	if status != "leased" {
		t.Errorf("redispatched queue row status=%q want leased (the worker leased it)", status)
	}
	if leasedBy != workerID {
		t.Errorf("redispatched queue row leased_by=%q want the worker identity %q", leasedBy, workerID)
	}
	if pending != 0 {
		t.Errorf("redispatched task has %d pending queue row(s) after the settle; want 0 (a second dispatch would leave one)", pending)
	}
	t.Logf("arm m counts: redispatched runs=%d (delta 1), schedulerClaims=0, queueRow(leased_by=%s,status=%s,pending=%d), control status=%s",
		asExecRunsFor(t, f, taskID), leasedBy, status, pending, f.taskStatus(t, control))
}

// asQueueRowsFor summarizes a task's queue rows for the arm-m assertions: the
// newest row's status and leased_by, plus the count of rows still PENDING (a
// pending row after the settle means a dispatch was enqueued but never taken).
func asQueueRowsFor(t *testing.T, f *asFixture, taskID string) (status, leasedBy string, pending int) {
	t.Helper()
	var leased sql.NullString
	err := f.db.QueryRow(`SELECT status, leased_by FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&status, &leased)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", 0
	}
	if err != nil {
		t.Fatalf("queue rows: %v", err)
	}
	if err := f.db.QueryRow(`SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending'`, taskID).Scan(&pending); err != nil {
		t.Fatalf("queue pending count: %v", err)
	}
	return status, leased.String, pending
}

// asAgentClaimsSince returns the changed_by values of claim rows for the task
// with rowid greater than floor that were written by the named agent. It is the
// attribution primitive arm m needs: the scheduler stamps bare agent ids
// ("daemon"), a worker stamps its own worker id, and the escalated run's earlier
// claim must not be read as fresh activity — hence both the agent filter and the
// rowid floor.
func asAgentClaimsSince(t *testing.T, f *asFixture, taskID string, floor int64, agent string) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT rowid, changed_by, reason FROM task_status_log WHERE task_id=? AND rowid>? ORDER BY rowid ASC`, taskID, floor)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var rowid int64
		var by, reason string
		if err := rows.Scan(&rowid, &by, &reason); err != nil {
			t.Fatal(err)
		}
		if by == agent && strings.Contains(strings.ToLower(reason), "claim") {
			out = append(out, by)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// asHasLivenessRowFor reports whether worker_liveness holds a row for the
// project root. It is the guard's own input, asserted directly so a liveness
// assertion cannot be satisfied by a row written for another project.
func asHasLivenessRowFor(t *testing.T, f *asFixture, projectRoot string) bool {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM worker_liveness WHERE project_root=?`, projectRoot).Scan(&n); err != nil {
		t.Fatalf("worker_liveness count: %v", err)
	}
	return n > 0
}

// asLivenessRow returns the single worker_liveness row for the fixture project
// as "project_root=\tworker_id=\tlast_seen=", or "" when the table has no row.
func asLivenessRow(t *testing.T, f *asFixture) string {
	t.Helper()
	var root, worker, seen string
	err := f.db.QueryRow(`SELECT project_root, worker_id, last_seen FROM worker_liveness LIMIT 1`).Scan(&root, &worker, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("worker_liveness read: %v", err)
	}
	return root + "\t" + worker + "\t" + seen
}

// asDeleteLiveness removes the fixture project's liveness row (instrument).
func asDeleteLiveness(t *testing.T, f *asFixture, projectRoot string) {
	t.Helper()
	if _, err := f.db.Exec(`DELETE FROM worker_liveness WHERE project_root=?`, projectRoot); err != nil {
		t.Fatalf("delete liveness row: %v", err)
	}
}

// asEstablishRedispatchLiveness supplies e/i's synthetic admission input while
// retaining operator-selected pre-AS controls, which predate the liveness table
// and guard. Only an explicit WEFT_CAPSTONE_BINARY override permits an absent
// table; the TestMain-built current product must have it. Query errors fail, and
// redispatch still runs through the product's unchanged admission policy.
func asEstablishRedispatchLiveness(t *testing.T, f *asFixture) {
	t.Helper()
	var tables int
	if err := f.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='worker_liveness'`).Scan(&tables); err != nil {
		t.Fatalf("inspect worker_liveness schema: %v", err)
	}
	if tables == 0 {
		if os.Getenv("WEFT_CAPSTONE_BINARY") == "" {
			t.Fatal("worker_liveness table missing: the current product must have it")
		}
		t.Log("pre-liveness control schema: no synthetic worker pulse required")
		return
	}
	asInsertFreshLiveness(t, f, f.cli.Root)
}

// asInsertFreshLiveness records a liveness pulse for the fixture project root,
// exactly as a running worker daemon's heartbeat would, and asserts the write
// landed under the key the guard reads.
func asInsertFreshLiveness(t *testing.T, f *asFixture, projectRoot string) {
	t.Helper()
	now := timefmt.Format(time.Now().UTC())
	if _, err := f.db.Exec(
		`INSERT INTO worker_liveness (project_root, worker_id, last_seen, updated_at) VALUES (?,?,?,?) `+
			`ON CONFLICT(project_root) DO UPDATE SET worker_id=excluded.worker_id, last_seen=excluded.last_seen, updated_at=excluded.updated_at`,
		projectRoot, "as-liveness-worker", now, now,
	); err != nil {
		t.Fatalf("insert liveness pulse: %v", err)
	}
	if got := asLivenessRow(t, f); !strings.HasPrefix(got, projectRoot+"\t") {
		t.Fatalf("instrument: liveness row key mismatch: %q want prefix %q", got, projectRoot)
	}
}

// asTaskInRelease creates a task linked to an explicit release so it shares the
// scheduler's release scope (a task with no release has no scope and is never
// on the frontier).
func asTaskInRelease(t *testing.T, f *e2eutil.CLIFixture, projectID, releaseID, title string) string {
	t.Helper()
	return e2eutil.LocalID(t, f.Object(t, "tasks", "create",
		"--project-id", projectID, "--release-id", releaseID, "--name", title, "--description", "LOCAL_WORKER_SUCCESS",
		"--release-addition-approved-by", "fixture operator", "--release-addition-reason", "exercise redispatch release scope"))
}

// A transfer receipt is possible only after Service has accepted the exact
// scheduler occurrence. A duplicate positive is a failure, not extra evidence.
func asSchedulerTransferred(t *testing.T, f *asFixture, taskID string) bool {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_transfer' AND json_extract(binding,'$.task_id')=?`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n > 1 {
		t.Fatalf("multiple scheduler transfers for control %s: %d", taskID, n)
	}
	return n == 1
}
