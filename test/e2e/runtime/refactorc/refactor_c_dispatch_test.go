// Package refactorc holds the Refactor C integration capstone: dispatch,
// settlement and verification boundaries end to end.
//
// Everything here runs against the real host binary and the staged bundled
// weft-local plugin over the real MCP surface. No dispatch service, plugin or
// store is mocked; the only fake is the work generator (the shared local-worker
// harness's fake codex shim), which is the same seam the rest of test/e2e uses.
package refactorc

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// deadJudgeWorkflow routes an attempt through a single llm_review gate whose
// provider endpoint refuses every connection. With no on_unavailable declared,
// the gate outcome is GATE_UNAVAILABLE and the default policy escalates, which
// is the cheapest injection-free way to reach an escalated task.
const deadJudgeWorkflow = `
process: {name: refactor-c-availability}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: llm_review
gates:
  llm_review: {}
`

// writeDeadJudge installs a project-local review plugin whose endpoint is a
// closed TCP port, so the llm_review gate is unavailable and escalates.
func writeDeadJudge(t *testing.T, root string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["llm_review"],
		"config":{"review_kind_by_type":{"llm_review":["change"]}}}}}`, address)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
}

// queueRowCount counts every task_queue row for a task, so a "no extra row"
// assertion cannot pass vacuously over an empty set.
func queueRowCount(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) int {
	t.Helper()
	var count int
	if err := env.DB.QueryRow("SELECT COUNT(*) FROM task_queue WHERE task_id=?", task).Scan(&count); err != nil {
		t.Fatalf("count task_queue rows for %s: %v", task, err)
	}
	return count
}

// newestQueueRunID reads the run identity from the most recently inserted
// queue row for the task. The run identity is an immutable admission fact on
// the row (internal/daemon/dispatch/queue.go), so reading the column is the
// boundary the idempotency assertion cares about.
func newestQueueRunID(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) string {
	t.Helper()
	var runID string
	if err := env.DB.QueryRow("SELECT run_id FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1", task).Scan(&runID); err != nil {
		t.Fatalf("read newest queue run_id: %v", err)
	}
	return runID
}

// pendingEscalations reads the daemon's pending-escalation list through the
// public MCP action the redispatch use case itself consults.
func pendingEscalations(t *testing.T, env *e2eutil.LocalWorkerEnv) []map[string]any {
	t.Helper()
	body := e2eutil.ToolObject(t, env.MCP.CallTool("daemon", map[string]any{"action": "list_escalations"}))
	raw, err := json.Marshal(body["escalations"])
	if err != nil {
		t.Fatalf("marshal escalations: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode escalations %s: %v", raw, err)
	}
	return items
}

// waitForPendingEscalation replaces a status-only wait, which races the
// worker -> plugin escalation outbox -> daemon.db handoff: the task can read
// `escalated` before its escalation context is visible, and a redispatch in
// that window is refused with "escalated but has no pending escalation
// context" (internal/daemon/dispatch/redispatch.go loadRedispatchContext). The
// redispatch use case resolves its occurrence through ListPendingEscalations,
// so readiness is that same pending escalation being visible.
func waitForPendingEscalation(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) {
	t.Helper()
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		for _, esc := range pendingEscalations(t, env) {
			if taskID, _ := esc["task_id"].(string); taskID == task {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s is escalated but no pending escalation became visible within %s", task, e2eutil.WorkerTerminalTimeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// escalateFirstAttempt drives an enqueue through the real MCP path, runs one
// worker attempt, and waits for the llm_review release to escalate the task.
func escalateFirstAttempt(t *testing.T, env *e2eutil.LocalWorkerEnv) (project, task string) {
	t.Helper()
	writeDeadJudge(t, env.Root)
	writeFile(t, filepath.Join(env.Root, ".weft", "process.yaml"), deadJudgeWorkflow)

	project = env.CreateProject(t, "refactor c dispatch")
	task = env.CreateTask(t, project, "redispatch idempotency", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")

	env.StartWorker(t)
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	env.WaitForExecLogLines(t, 1, e2eutil.WorkerTerminalTimeout)
	// The escalation context reaches daemon.db asynchronously after the status
	// flips; wait for the pending escalation the redispatch path requires.
	waitForPendingEscalation(t, env, task)
	return project, task
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil { // #nosec G306 -- test-owned fixture beneath the isolated temp project.
		t.Fatalf("write %s: %v", path, err)
	}
}

// newestQueueAdmission reads the immutable admission facts of the most recently
// inserted queue row: its run identity and the run it supersedes.
func newestQueueAdmission(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) (runID, predecessorRunID string) {
	t.Helper()
	var predecessor *string
	if err := env.DB.QueryRow("SELECT run_id, predecessor_run_id FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1", task).Scan(&runID, &predecessor); err != nil {
		t.Fatalf("read newest queue admission: %v", err)
	}
	if predecessor != nil {
		predecessorRunID = *predecessor
	}
	return runID, predecessorRunID
}

// TestRefactorC_RedispatchPreservesRunLineage covers the ordered-effects claim
// of the extracted redispatch use case end to end: the enqueue-backed first
// attempt records a run; the redispatch creates exactly ONE new queue row whose
// predecessor_run_id is that first run, proving the effect order
// (admit -> record -> enqueue) survived the extraction.
func TestRefactorC_RedispatchPreservesRunLineage(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)

	_, task := escalateFirstAttempt(t, env)
	before := queueRowCount(t, env, task)
	firstRun, _ := newestQueueAdmission(t, env, task)
	if firstRun == "" {
		t.Fatalf("first attempt recorded no run identity (queue rows=%d)", before)
	}

	raw := env.MCP.CallTool("daemon", map[string]any{
		"action":  "redispatch",
		"task_id": task,
		"model":   "gpt-5",
	})
	result := e2eutil.ToolObject(t, raw)
	if status, _ := result["status"].(string); status != "redispatched" {
		t.Fatalf("redispatch status = %v; raw=%s", result["status"], raw)
	}

	if got := queueRowCount(t, env, task); got != before+1 {
		t.Fatalf("redispatch queue rows = %d, want %d (exactly one new row)", got, before+1)
	}
	newRun, predecessor := newestQueueAdmission(t, env, task)
	if newRun == "" || newRun == firstRun {
		t.Fatalf("redispatch did not mint a new run: first=%q new=%q", firstRun, newRun)
	}
	if predecessor != firstRun {
		t.Fatalf("redispatched run predecessor = %q, want the first run %q (ordered effects broken)", predecessor, firstRun)
	}
	if outcomeRun, _ := result["run_id"].(string); outcomeRun != newRun {
		t.Fatalf("redispatch outcome run_id = %q, want the inserted row run %q", outcomeRun, newRun)
	}
}

// TestRefactorC_RedispatchRetryExactlyOneQueueRow pins the idempotency-key
// boundary the extracted redispatch use case must preserve: a redispatch that is
// retried with the SAME admission key after the first call already took effect
// (the lost-acknowledgment replay) must return the SAME frozen run identity and
// must not insert a second queue row.
//
// The admission key is the producer identity the submission journal keys on
// (internal/daemon/dispatch/admission.go); the retry is driven through the real
// MCP `daemon action=redispatch` surface, never by mocking the dispatch service.
func TestRefactorC_RedispatchRetryExactlyOneQueueRow(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)

	_, task := escalateFirstAttempt(t, env)

	before := queueRowCount(t, env, task)

	const admissionKey = "refactor-c-lost-ack"
	call := func() map[string]any {
		t.Helper()
		raw := env.MCP.CallTool("daemon", map[string]any{
			"action":        "redispatch",
			"task_id":       task,
			"model":         "gpt-5",
			"admission_key": admissionKey,
		})
		result := e2eutil.ToolObject(t, raw)
		if status, _ := result["status"].(string); status != "redispatched" {
			t.Fatalf("redispatch status = %v; raw=%s", result["status"], raw)
		}
		return result
	}

	first := call()
	afterFirst := queueRowCount(t, env, task)
	if afterFirst != before+1 {
		t.Fatalf("first redispatch queue rows = %d, want %d (exactly one new row)", afterFirst, before+1)
	}

	// The retry simulates the acknowledgment to the first call being lost: the
	// caller resends the identical request under the identical key.
	retry := call()
	afterRetry := queueRowCount(t, env, task)
	if afterRetry != afterFirst {
		t.Fatalf("retried redispatch added a queue row: before retry=%d after retry=%d (idempotency key lost)", afterFirst, afterRetry)
	}
	firstRun, _ := first["run_id"].(string)
	retryRun, _ := retry["run_id"].(string)
	if firstRun == "" || retryRun == "" || firstRun != retryRun {
		t.Fatalf("retry minted a new run: first run_id=%q retry run_id=%q", firstRun, retryRun)
	}
	if newestRun := newestQueueRunID(t, env, task); newestRun != firstRun {
		t.Fatalf("newest queue row run_id = %q, want the replayed run %q", newestRun, firstRun)
	}

	// Positive control: the admission_key was actually carried on the request,
	// not silently generated (a generated key would still mint one row here, so
	// this distinguishes an honoured producer key from an accepted-and-ignored
	// one).
	if got, _ := first["admission_key"].(string); got != admissionKey {
		t.Fatalf("first redispatch admission_key = %q, want %q", got, admissionKey)
	}
}
