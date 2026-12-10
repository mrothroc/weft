//go:build unix

package capstones

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// asProgressWorkflow is a tier file workflow with STOCK status vocabulary, NO
// gate bindings and NO preconditions. That matters: it makes the ONLY thing
// that can fail a run the progress/state acknowledgment itself, so neither a
// gate nor the approved_design_if_required precondition can explain a failure.
const asProgressWorkflow = `process: {name: as-progress, version: "1.0", description: "AS progress-failure fixture"}
initial: todo
states:
  - {name: todo, claimable: true, claim_target: claimed}
  - {name: claimed}
  - {name: in_progress, executor_action: implement}
  - {name: finishing}
  - {name: blocked}
  - {name: completed, terminal: true, terminal_kind: success, terminal_order: 0}
  - {name: cancelled, terminal: true, terminal_kind: failure, terminal_order: 0}
transitions:
  - from: todo
    to: [claimed, blocked]
  - from: claimed
    to: [in_progress, todo, blocked]
  - from: in_progress
    to: [finishing, todo, blocked]
  - from: finishing
    to: [completed, blocked]
  - from: blocked
    to: [todo]
universal_transitions: [cancelled]
gate_bindings: []
preconditions: []
gates: {}
`

// asProgressReportFailure is arm (a): a report whose acknowledgment is refused
// (a1) or unavailable (a2) FAILS the task instead of reading as success.
func asProgressReportFailure(t *testing.T, binary string) {
	t.Run("a1_refused", func(t *testing.T) { asProgressRefusedFailsTask(t, binary) })
	t.Run("a2_unavailable", func(t *testing.T) { asProgressUnavailableFailsTask(t, binary) })
}

// asProgressFixture builds the fixture and REPLACES the project workflow file
// `weft init` wrote, BEFORE the MCP session starts (newASFixture's startMCP is
// lazy, so nothing has read the file yet).
func asProgressFixture(t *testing.T, binary string) *asFixture {
	t.Helper()
	f := newASFixture(t, binary)
	path := filepath.Join(f.cli.Root, ".weft", "workflows", "default.yaml")
	if err := os.WriteFile(path, []byte(asProgressWorkflow), 0o644); err != nil {
		t.Fatalf("write as-progress workflow: %v", err)
	}
	return f
}

// asStartPlainRun creates a plain (todo) task, enqueues it, starts the worker
// and waits until the engine is at the implement prompt (still blocked on the
// release file). It returns the fixture and task id.
func asStartPlainRun(t *testing.T, binary, title string) (*asFixture, string) {
	t.Helper()
	f := asProgressFixture(t, binary)
	p := f.cli.Project(t)
	taskID := f.cli.Task(t, p, title)
	if result := f.enqueue(t, map[string]any{"task_id": taskID}); result.IsError {
		t.Fatalf("plain enqueue must be admitted; refused: %s", result.Content[0].Text)
	}
	f.startWorker(t)
	lines := f.waitExecLines(t, 2, 30*time.Second)
	if !asHasLine(lines, "start "+taskID) {
		t.Fatalf("no engine start line for %s; exec log=%v", taskID, lines)
	}
	if !asHasLine(lines, "prompt "+taskID+" implement") {
		t.Fatalf("the engine prompt is not the implement stage; exec log=%v", lines)
	}
	return f, taskID
}

// asProgressRefusedFailsTask is a1. An OPERATOR invalidates the run through the
// CLI while the engine is blocked (tasks update on the task: in_progress ->
// todo), then the engine is released. The next acknowledgment the runner makes
// is REFUSED and the task must FAIL rather than read as success.
//
// WHICH REPORT IS REFUSED: not the progress report — the runner ACKS THE ENTERED
// STATE before reporting progress for it, and the state ack and a progress
// report share ONE ownership check (TaskService.EnterWorkflowState and
// TaskService.LogProgress both require an owned work status). The blocked reason
// and the receipt's attempted_message are asserted below so the claim is
// measured, not assumed: `operation:"workflow_state" from in_progress ->
// finishing`, not `workflow_state:"in_progress"`.
func asProgressRefusedFailsTask(t *testing.T, binary string) {
	t.Helper()
	f, taskID := asStartPlainRun(t, binary, "as a1")
	if got := f.taskStatus(t, taskID); got != "in_progress" {
		t.Fatalf("instrument: task status=%q want in_progress", got)
	}
	// The operator invalidates the run: the task is no longer in an owned work
	// status. This is a LIFECYCLE update, not injected task/queue state.
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields", `{"status":"todo"}`)
	if got := f.taskStatus(t, taskID); got != "todo" {
		t.Fatalf("instrument: operator update did not land; status=%q", got)
	}
	f.releaseEngine(t)
	f.waitQueueTerminal(t, taskID, 60*time.Second)

	if got := f.taskStatus(t, taskID); got != "blocked" {
		t.Errorf("a1: task status=%q want blocked (a refused report must FAIL the task)", got)
	}
	if got := f.claim(t, taskID); got != "" {
		t.Errorf("a1: claim not cleared: claimed_by=%q", got)
	}
	if got := f.queueStatus(t, taskID); got != "failed" {
		t.Errorf("a1: queue status=%q want failed", got)
	}
	blocked := f.blockedTransitions(t, taskID)
	if len(blocked) != 1 {
		t.Errorf("a1: blocked transitions=%d want exactly 1; all=%v", len(blocked), f.transitions(t, taskID))
	}
	reason := ""
	if len(blocked) == 1 {
		reason = blocked[0].Reason
	}
	t.Logf("a1 BLOCKED REASON: %s", reason)
	if !strings.Contains(reason, "REPORT_REFUSED") {
		t.Errorf("a1: blocked reason missing REPORT_REFUSED; reason=%s", reason)
	}
	receipt := f.progressFailure(t, taskID)
	if receipt == nil {
		t.Fatalf("a1: no progress_report_failure receipt")
	}
	t.Logf("a1 RECEIPT: outcome=%s attempted=%s cause=%s", receipt.Outcome, receipt.AttemptedMessage, receipt.Cause)
	if receipt.Outcome != "refused" {
		t.Errorf("a1: receipt outcome=%q want refused", receipt.Outcome)
	}
	// Measured claim: this refused report was the STATE ACK of the traversed
	// edge into the next state, not a progress report for a state.
	if !strings.Contains(receipt.AttemptedMessage, `"operation":"workflow_state"`) {
		t.Errorf("a1: refused report is not a state ack; attempted_message=%s", receipt.AttemptedMessage)
	}
	if strings.Contains(receipt.AttemptedMessage, `"workflow_state":"`) {
		t.Errorf("a1: refused report was a PROGRESS report, not a state ack; attempted_message=%s", receipt.AttemptedMessage)
	}
}

// asProgressUnavailableFailsTask is a2. A GENUINE PROGRESS report whose store
// write fails must classify as UNAVAILABLE (distinct from REFUSED) and FAIL the
// task.
//
// The fault is SCHEMA FAULT INJECTION, not injected task or queue state: a
// BEFORE INSERT trigger on task_progress ABORTs only when the inserted notes are
// the in_progress workflow progress JSON. A RAISE(ABORT, ...) is a plain store
// error, not a plugin sentinel, so it must classify as unavailable.
//
// The pattern deliberately excludes receipts: a receipt embeds the progress
// message as an ESCAPED JSON string (\"workflow_state\":...), which does not
// match the unescaped literal, and the NOT LIKE guard excludes
// progress_report_failure rows outright. The state ack for in_progress is a
// DIFFERENT notes shape (kind=workflow_state_entry), so it does not match either
// — its presence is asserted below as the non-vacuity check that the fault hit
// the progress report and not the ack.
func asProgressUnavailableFailsTask(t *testing.T, binary string) {
	t.Helper()
	f := asProgressFixture(t, binary)
	p := f.cli.Project(t)
	taskID := f.cli.Task(t, p, "as a2")

	const trigger = `CREATE TRIGGER as_progress_fault BEFORE INSERT ON task_progress
WHEN NEW.notes LIKE '%"workflow_state":"in_progress"%' AND NEW.notes NOT LIKE '%progress_report_failure%'
BEGIN SELECT RAISE(ABORT, 'as capstone: store unavailable'); END;`
	if _, err := f.db.Exec(trigger); err != nil {
		t.Fatalf("install progress-fault trigger: %v", err)
	}
	t.Cleanup(func() { _, _ = f.db.Exec(`DROP TRIGGER IF EXISTS as_progress_fault`) })
	var triggers int
	if err := f.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='as_progress_fault'`).Scan(&triggers); err != nil {
		t.Fatal(err)
	}
	if triggers != 1 {
		t.Fatalf("non-vacuity: progress-fault trigger not installed (count=%d)", triggers)
	}

	if result := f.enqueue(t, map[string]any{"task_id": taskID}); result.IsError {
		t.Fatalf("enqueue must be admitted; refused: %s", result.Content[0].Text)
	}
	f.releaseEngine(t) // a2 must not hang: the fault precedes execution, asserted below.
	f.startWorker(t)
	f.waitQueueTerminal(t, taskID, 60*time.Second)

	if got := f.taskStatus(t, taskID); got != "blocked" {
		t.Errorf("a2: task status=%q want blocked", got)
	}
	blocked := f.blockedTransitions(t, taskID)
	if len(blocked) != 1 {
		t.Errorf("a2: blocked transitions=%d want exactly 1; all=%v", len(blocked), f.transitions(t, taskID))
	}
	reason := ""
	if len(blocked) == 1 {
		reason = blocked[0].Reason
	}
	t.Logf("a2 BLOCKED REASON: %s", reason)
	if !strings.Contains(reason, "REPORT_UNAVAILABLE") {
		t.Errorf("a2: blocked reason missing REPORT_UNAVAILABLE; reason=%s", reason)
	}
	receipt := f.progressFailure(t, taskID)
	if receipt == nil {
		t.Fatalf("a2: no progress_report_failure receipt")
	}
	t.Logf("a2 RECEIPT: outcome=%s attempted=%s cause=%s", receipt.Outcome, receipt.AttemptedMessage, receipt.Cause)
	if receipt.Outcome != "unavailable" {
		t.Errorf("a2: receipt outcome=%q want unavailable", receipt.Outcome)
	}
	if got := f.queueStatus(t, taskID); got != "failed" {
		t.Errorf("a2: queue status=%q want failed", got)
	}
	// Non-vacuity: the in_progress state ack DID land, so the fault hit the
	// progress report rather than a write that never happened.
	if !asHasReceipt(t, f, taskID, `%"kind":"workflow_state_entry"%`, `%"state":"in_progress"%`) {
		t.Errorf("a2: the in_progress state ack receipt is missing; the fault may have hit the ack")
	}
	// The progress for in_progress precedes execution, so the engine never ran.
	for _, line := range f.execLines(t) {
		if strings.HasPrefix(line, "start ") || strings.HasPrefix(line, "prompt ") {
			t.Errorf("a2: the engine ran despite the progress fault: %q", line)
		}
	}
}

// asHasReceipt reports whether any of the task's task_progress rows matches
// every pattern.
func asHasReceipt(t *testing.T, f *asFixture, taskID string, patterns ...string) bool {
	t.Helper()
	query := `SELECT count(*) FROM task_progress WHERE task_id = ?`
	args := []any{taskID}
	for _, p := range patterns {
		query += ` AND notes LIKE ?`
		args = append(args, p)
	}
	var n int
	if err := f.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("task_progress receipt query: %v", err)
	}
	return n > 0
}
