package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAFResumeWorkspaceContract verifies that budget escalations preserve their
// recorded workspace for inspection and redispatch provisions a fresh workspace.
func TestAFResumeWorkspaceContract(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e2eutil.WriteReviewGateVerdict(w, r, false)
	}))
	defer srv.Close()
	dir := filepath.Join(env.Root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":%q,"components":{"review":{"enabled":true,"handles_gate_types":["verification","acceptance_check","code_review","design_review","llm_review"],
		"config":{"review_kind_by_type":{"verification":[],"acceptance_check":[],"code_review":["change"],"design_review":["change"],"llm_review":["change"]}}}}}`, srv.URL)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	project := e2eutil.StringField(t, e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{
		"action": "create", "name": "resume workspace", "process_name": "software-engineering",
	})), "id")
	projectRaw := env.MCP.CallTool("projects", map[string]any{"action": "get", "project_id": project})
	t.Logf("projects get JSON=%s", projectRaw)
	if got := e2eutil.ToolObject(t, projectRaw)["process_name"]; got != "software-engineering" {
		t.Fatalf("process_name=%v", got)
	}
	task := env.CreateTask(t, project, "budget exhaustion workspace", "LOCAL_WORKER_SUCCESS")
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	enqueue := env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "task_id": task, "executor": "codex", "workflow": "software-engineering", "model": "gpt-5"})
	if got := e2eutil.ToolObject(t, enqueue)["status"]; got != "enqueued" {
		t.Fatalf("enqueue status=%v", got)
	}
	// Change only the first run budget; retain the shipped resolved workflow.
	var raw []byte
	if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=?", task).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	contract, ok := payload["contract"].(map[string]any)
	if !ok {
		t.Fatalf("missing queue contract: %s", raw)
	}
	contract["revision_budget"] = 2
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.DB.Exec("UPDATE task_queue SET task_spec=? WHERE task_id=?", raw, task); err != nil {
		t.Fatal(err)
	}
	stderrPath, stopWorker := afStartWorker(t, env)
	env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	daemonDB := filepath.Join(env.Root, ".weft", "daemon.db")
	first := e2eutil.AFWaitEscalations(t, daemonDB, task, 1)[0]
	e2eutil.AFLogBudgetEscalation(t, first, 3)
	e2eutil.AFPreservedWorkspace(t, first.Path)
	t.Logf("OBSERVED after escalation: worktree_path=%s exists=%v", first.Path, e2eutil.AFWorkspaceExists(t, first.Path))
	// resolveModelName accepts this model value in local mode; a redispatch
	// refusal is a hard failure of the workspace contract test. This fresh
	// session is now incidental rather than required — a cold session can
	// redispatch in place, pinned by
	// TestAJDaemonDBCreatedAfterMCPStartStillRedispatches.
	resumeMCP := e2eutil.StartMCPWithEnv(t, env.DBPath, env.Root,
		"PATH="+env.PathEnv, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue)
	raw = resumeMCP.CallTool("daemon", map[string]any{"action": "redispatch", "task_id": task, "model": "gpt-5", "executor": "codex"})
	t.Logf("redispatch tool result JSON=%s", raw)
	result := e2eutil.ParseToolResult(t, raw)
	if result.IsError {
		e2eutil.AFLogWorkerStderr(t, stderrPath)
		t.Fatalf("redispatch failed: %s task=%+v task_queue rows=%s", raw, env.GetTask(t, task), afQueueSnapshot(t, env, task))
	}
	if status := e2eutil.ToolObject(t, raw)["status"]; status != "redispatched" {
		t.Fatalf("redispatch status=%v", status)
	}
	// Poll every queue row: status transitions may be faster than a sample.
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	previous := ""
	for {
		snapshot := afQueueSnapshot(t, env, task)
		if snapshot != previous {
			t.Logf("task_queue rows=%s", snapshot)
			previous = snapshot
		}
		count, countErr := e2eutil.AFEscalationCount(daemonDB, task)
		if countErr != nil {
			t.Fatal(countErr)
		}
		if count >= 2 {
			break
		}
		stderr, err := os.ReadFile(stderrPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(stderr), "ack task") || time.Now().After(deadline) {
			e2eutil.AFLogWorkerStderr(t, stderrPath)
			t.Fatalf("resume stopped: task=%+v escalation_count=%d task_queue rows=%s", env.GetTask(t, task), count, snapshot)
		}
		time.Sleep(25 * time.Millisecond)
	}
	rows := e2eutil.AFWaitEscalations(t, daemonDB, task, 2)
	second := rows[1]
	e2eutil.AFLogBudgetEscalation(t, second, 11)
	// The row is delivered before RunWorkflow's deferred cleanup. Wait for the
	// worker to exit so the filesystem assertions cannot race that defer.
	stopWorker()
	e2eutil.AFPreservedWorkspace(t, second.Path)
	if first.Path == second.Path {
		t.Fatalf("redispatch reused workspace %s", first.Path)
	}
	if !e2eutil.AFWorkspaceExists(t, first.Path) {
		t.Fatalf("cleanup removed first workspace after redispatch: %s", first.Path)
	}

	status := env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	t.Logf("OBSERVED after resume: first=%s exists=%v second=%s exists=%v same=%v", first.Path, e2eutil.AFWorkspaceExists(t, first.Path), second.Path, e2eutil.AFWorkspaceExists(t, second.Path), first.Path == second.Path)
	t.Logf("OBSERVED task status after resume: %s", status.Status)
	t.Logf("task_queue rows=%s", afQueueSnapshot(t, env, task))
}

// wantEscalatedQueueStatus is the task_queue status a worker escalation leaves
// behind. DECIDED: KB ca1f3643-22dd-4d93-8e9c-5afa63c4ae76 (superseding
// 038ea569-e370-4df3-ace6-1fb9c0499134) settled on the EXISTING "failed" value
// rather than adding a new "released" disposition — it is the same value the
// engine-failure path already produces for the same logical outcome, and the
// authoritative escalation disposition lives in the escalations table rather
// than in the queue row. The invariant under test remains the NEGATIVE one — the
// escalated row must not stay "leased" — which is what the defect violated.
const wantEscalatedQueueStatus = "failed"

// afQueueRow is one task_queue row observed read-only.
type afQueueRow struct{ id, status string }

// afQueueRows reads every task_queue row for the task in rowid order. It fails
// loudly on an EMPTY set: a "no row is leased" assertion iterated over zero rows
// passes without observing anything, which is the vacuous-green trap.
func afQueueRows(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) []afQueueRow {
	t.Helper()
	rows, err := env.DB.Query("SELECT id,status FROM task_queue WHERE task_id=? ORDER BY rowid", task)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []afQueueRow
	for rows.Next() {
		var r afQueueRow
		if err := rows.Scan(&r.id, &r.status); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("task_queue has NO rows for %s: a leased-row assertion over an empty set passes vacuously", task)
	}
	return out
}

// afAssertNoLeasedQueueRow asserts that no task_queue row for the task is left
// in the transient "leased" state, returning the observed rows for further
// assertions. The row set is guaranteed non-empty by afQueueRows.
func afAssertNoLeasedQueueRow(t *testing.T, env *e2eutil.LocalWorkerEnv, task, stage string) []afQueueRow {
	t.Helper()
	rows := afQueueRows(t, env, task)
	var leased []string
	for _, r := range rows {
		if r.status == "leased" {
			leased = append(leased, r.id)
		}
	}
	if len(leased) > 0 {
		t.Errorf("%s: task_queue still has leased row(s) %v; all rows=%s", stage, leased, afQueueSnapshot(t, env, task))
	}
	return rows
}

// TestAFEscalationReleasesQueueRow is the AC1 regression: after a WORKFLOW
// escalation the queue row must not be left "leased", and a subsequent
// redispatch must not orphan a leased row.
//
// It deliberately does NOT reuse TestLocalWorkerE2E_EnqueueLeaseExecuteFail's
// path: that path escalates through reporter.Fail, so handleFail already sweeps
// the row and the defect is MASKED there. The live defect is on the workflow
// path, where core/worker/workflow_retry.go escalates WITHOUT calling
// reporter.Fail (a Fail would conflict with the escalated task status), so
// reporter.Escalate runs alone and nothing sweeps the queue row.
func TestAFEscalationReleasesQueueRow(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e2eutil.WriteReviewGateVerdict(w, r, false)
	}))
	defer srv.Close()
	dir := filepath.Join(env.Root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":%q,"components":{"review":{"enabled":true,"handles_gate_types":["verification","acceptance_check","code_review","design_review","llm_review"],
		"config":{"review_kind_by_type":{"verification":[],"acceptance_check":[],"code_review":["change"],"design_review":["change"],"llm_review":["change"]}}}}}`, srv.URL)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	project := e2eutil.StringField(t, e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{
		"action": "create", "name": "escalation queue release", "process_name": "software-engineering",
	})), "id")
	task := env.CreateTask(t, project, "escalation queue release", "LOCAL_WORKER_SUCCESS")
	// Enqueue through the real CLI/MCP path with the shipped workflow. The
	// revision budget is NOT tweaked here: injecting task state with SQL is
	// forbidden by test/e2e/AGENTS.md, and the default budget still escalates
	// because the gate always rejects.
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	enqueue := env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "task_id": task, "executor": "codex", "workflow": "software-engineering", "model": "gpt-5"})
	if got := e2eutil.ToolObject(t, enqueue)["status"]; got != "enqueued" {
		t.Fatalf("enqueue status=%v", got)
	}

	stderrPath, stopWorker := afStartWorker(t, env)
	env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	daemonDB := filepath.Join(env.Root, ".weft", "daemon.db")
	e2eutil.AFWaitEscalations(t, daemonDB, task, 1)

	// Stage 1: the workflow escalation is done. The stranded row must not be
	// left leased.
	//
	// stopWorker is the BARRIER, not decoration: handleEscalate commits the
	// escalations row and only then sweeps the queue row, two separate commits
	// in the PLUGIN process (a grandchild of the worker). Waiting for the
	// escalation count therefore does NOT mean the sweep has committed; only
	// stopping the worker does. e2eutil.StopProcessGroup returns once the
	// worker's whole process tree, including that plugin, has exited — so the
	// sweep has either committed or the writer is gone, and the row read below
	// cannot race it. An earlier stop that signalled only the worker's direct
	// child let the plugin outlive this barrier, which is what made this
	// assertion flaky.
	stopWorker()
	rows := afAssertNoLeasedQueueRow(t, env, task, "after workflow escalation")
	if len(rows) != 1 {
		t.Errorf("after workflow escalation: task_queue rows=%d, want exactly 1: %s", len(rows), afQueueSnapshot(t, env, task))
	}
	if rows[0].status != wantEscalatedQueueStatus {
		t.Errorf("escalated row status=%q, want %q (the escalated row must leave the transient 'leased' state)", rows[0].status, wantEscalatedQueueStatus)
	}

	// Stage 2: redispatch enqueues a NEW row. Nothing may be left leased and the
	// old row must still be present, so an orphaned first row cannot hide.
	//
	// Redispatch is refused unless a worker daemon is draining the queue (its
	// liveness pulse). The stage-1 worker is already stopped, so its pulse is
	// not evidence of a consumer: the test used to pass only because that stale
	// row usually survived the stop, and failed with "no worker pulse recorded"
	// when it did not (a clean-stop deregistration, or a first pulse that was
	// never written under load). So the resuming worker starts BEFORE redispatch
	// and redispatch waits for that live worker's pulse.
	stderrPath2, stopWorker2 := afStartWorker(t, env)
	afWaitWorkerPulse(t, env, stderrPath2)
	resumeMCP := e2eutil.StartMCPWithEnv(t, env.DBPath, env.Root,
		"PATH="+env.PathEnv, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue)
	raw := resumeMCP.CallTool("daemon", map[string]any{"action": "redispatch", "task_id": task, "model": "gpt-5", "executor": "codex"})
	if result := e2eutil.ParseToolResult(t, raw); result.IsError {
		e2eutil.AFLogWorkerStderr(t, stderrPath)
		t.Fatalf("redispatch failed: %s", raw)
	}
	if status := e2eutil.ToolObject(t, raw)["status"]; status != "redispatched" {
		t.Fatalf("redispatch status=%v", status)
	}

	// Run the resumed attempt (on the worker started above) to its own terminal
	// escalation, then assert. (While it executes the new row is legitimately
	// leased; the worker is stopped below so the assertion observes only the
	// settled state.)
	//
	// The stop below is the BARRIER, for the same reason as stage 1: the
	// escalated row is released by a sweep that handleEscalate runs AFTER it
	// commits the escalations row. e2eutil.StopProcessGroup returns only once
	// the worker's whole process tree — including the plugin, where both
	// commits happen — has exited, so the sweep has committed or the writer is
	// gone before the row is read.
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		count, countErr := e2eutil.AFEscalationCount(daemonDB, task)
		if countErr != nil {
			t.Fatal(countErr)
		}
		if count >= 2 {
			break
		}
		if time.Now().After(deadline) {
			e2eutil.AFLogWorkerStderr(t, stderrPath2)
			t.Fatalf("resumed attempt did not escalate: task=%+v task_queue rows=%s", env.GetTask(t, task), afQueueSnapshot(t, env, task))
		}
		time.Sleep(25 * time.Millisecond)
	}
	env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	stopWorker2()

	rows = afAssertNoLeasedQueueRow(t, env, task, "after redispatch")
	if len(rows) < 2 {
		t.Errorf("after redispatch: task_queue rows=%d, want >= 2 (the escalated row plus the redispatched row): %s", len(rows), afQueueSnapshot(t, env, task))
	}
	t.Logf("task_queue rows=%s", afQueueSnapshot(t, env, task))
}

// afWaitWorkerPulse blocks until a worker has recorded its liveness pulse. The
// test's store is private to this test, so any worker_liveness row is this
// project's (reading by row avoids comparing /var and /private/var spellings of
// the same temp root).
func afWaitWorkerPulse(t *testing.T, e *e2eutil.LocalWorkerEnv, stderrPath string) {
	t.Helper()
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		var n int
		if err := e.DB.QueryRow(`SELECT count(*) FROM worker_liveness`).Scan(&n); err != nil {
			t.Fatalf("worker_liveness read: %v", err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			e2eutil.AFLogWorkerStderr(t, stderrPath)
			t.Fatalf("worker recorded no liveness pulse within %s", e2eutil.WorkerTerminalTimeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func afStartWorker(t *testing.T, e *e2eutil.LocalWorkerEnv) (string, func()) {
	t.Helper()

	return e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "afStartWorker"), e.Root, e2eutil.BuildTestEnv(e.Home, e.DBPath,
		"PATH="+e.PathEnv, "E2E_ENGINE_EXEC_LOG="+e.ExecLog, "E2E_ENGINE_SLEEP_SECS="+e.SleepValue))
}

func afQueueSnapshot(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) string {
	t.Helper()
	rows, err := env.DB.Query("SELECT id,status FROM task_queue WHERE task_id=? ORDER BY rowid", task)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var statuses []string
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, id+":"+status)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(statuses, ", ")
}
