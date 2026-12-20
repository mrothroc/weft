package refactorb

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

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Refactor B: both runners honour one contract end to end. The worker, the
// staged plugin binary and the RunFinalizer are all real; only work generation
// (the fake codex shim) is fake.
//
// These tests live in their own package because they run one worker each;
// keeping them out of test/e2e/runtime keeps that package's wall time well
// inside the flat serial package timeout (SERIAL_TEST_TIMEOUT).

// statusHistory reads the public status history through the wire (not SQL),
// which is the harness contract for status history.
func statusHistory(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) []map[string]any {
	t.Helper()
	body := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{
		"action":  "list_status_history",
		"task_id": task,
		"limit":   200,
	}))
	raw, err := json.Marshal(body["history"])
	if err != nil {
		t.Fatalf("marshal status history: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("decode status history %s: %v", raw, err)
	}
	return entries
}

// countTerminalTransitions counts terminal dispositions
// (completed/failed/escalated). Reading through the wire, not SQL, is the
// harness contract for status history.
func countTerminalTransitions(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) int {
	t.Helper()
	terminal := 0
	for _, entry := range statusHistory(t, env, task) {
		switch entry["new_status"] {
		case "checked", "completed", "failed", "escalated":
			terminal++
		}
	}
	return terminal
}

// countFailDispositions counts the ordinary-infrastructure-failure disposition:
// a transition to blocked carrying the engine-crash reason. A second F report
// would append a second such transition.
func countFailDispositions(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) int {
	t.Helper()
	fails := 0
	for _, entry := range statusHistory(t, env, task) {
		if entry["new_status"] == "blocked" && strings.Contains(fmt.Sprint(entry["change_reason"]), "ENGINE_CRASH") {
			fails++
		}
	}
	return fails
}

// hasWorkflowEntry reports whether the task's status history contains a
// workflow-entry row ("workflow entered <stage>"). Only the WorkflowRunner
// writes such a row; the flat RunnerRuntime path never does. This is the
// discriminating observation that a lease ran the WorkflowRunner.
func hasWorkflowEntry(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) bool {
	t.Helper()
	for _, entry := range statusHistory(t, env, task) {
		if strings.HasPrefix(fmt.Sprint(entry["change_reason"]), "workflow entered ") {
			return true
		}
	}
	return false
}

// engineExecLog counts the fake engine's start/end lines for one task. One lease
// runs one engine execution, so the counts must be one of each; a second pair
// means the lease ran the engine twice.
func engineExecLog(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) (starts, ends int) {
	t.Helper()
	raw, err := os.ReadFile(env.ExecLog)
	if err != nil {
		t.Fatalf("read exec log: %v", err)
	}
	for _, line := range e2eutil.NonEmptyLines(string(raw)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != task {
			continue
		}
		switch fields[0] {
		case "start":
			starts++
		case "end":
			ends++
		}
	}
	return starts, ends
}

// writeProcessFixture writes the workflow the booted worker resolves for its
// project root.
func writeProcessFixture(t *testing.T, root, workflow string) {
	t.Helper()
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.WriteFile(path, []byte(workflow), 0o600); err != nil { // #nosec G304/G306 -- test-owned fixture beneath the isolated temp project.
		t.Fatalf("write process fixture %s: %v", path, err)
	}
}

// writeDeadjudge installs an HTTP review provider for the fixture gate types.
func writeDeadjudge(t *testing.T, root string, reject bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e2eutil.WriteReviewGateVerdict(w, r, !reject)
	}))
	t.Cleanup(srv.Close)
	dir := filepath.Join(root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// The auto-rewind workflow's two checks use the generic fixture verdict.
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":%q,"components":{"review":{"enabled":true,"handles_gate_types":["verification","acceptance_check","code_review","design_review","llm_review"],
		"config":{"review_kind_by_type":{"verification":[],"acceptance_check":[],"remote_check":[],"revision-check":[],"code_review":["change"],"design_review":["change"],"llm_review":["change"]}}}}}`, srv.URL)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil { // #nosec G306 -- non-secret test fixture.
		t.Fatal(err)
	}
	return srv
}

// setRevisionBudget rewrites the enqueued task's contract revision budget. This
// is the existing e2e precedent for adjusting the budget (af_resume_workspace);
// it changes a contract value, not task state.
func setRevisionBudget(t *testing.T, env *e2eutil.LocalWorkerEnv, task string, budget int) {
	t.Helper()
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
	contract["revision_budget"] = budget
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.DB.Exec("UPDATE task_queue SET task_spec=? WHERE task_id=?", raw, task); err != nil {
		t.Fatal(err)
	}
}

// flatWorkflow is a single work stage that completes on fake success.
const flatWorkflow = `
process: {name: refactor-b-flat}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
`

// autoRewindWorkflow mirrors the unit fixture
// core/worker.TestRunnerContract_Workflow_AutoGateRewind: an auto gate on
// inspect -> done rejects and rewinds to the previous work state (revising).
// A budget of zero makes the first rejection exhaust the lease-wide budget.
const autoRewindWorkflow = `
process: {name: refactor-b-auto-rewind}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: revising, executor_action: execute}
 - {name: in_progress}
 - {name: bridge}
 - {name: inspect}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [bridge]}
 - {from: bridge, to: [inspect]}
 - {from: revising, to: [inspect]}
 - {from: inspect, to: [done, revising]}
 - {from: done, to: [in_progress]}
 - {from: in_progress, to: [done]}
gate_bindings:
 - transition: {from: revising, to: inspect}
   gate: revision-check
 - transition: {from: inspect, to: done}
   gate: remote_check
   auto: true
gates:
  revision-check: {}
  remote_check: {}
`

// TestRefactorB_FlatRunnerExactlyOneTerminalReport — claim (a): a flat
// RunnerRuntime task reports exactly one terminal outcome per lease.
func TestRefactorB_FlatRunnerExactlyOneTerminalReport(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	// No .weft/process.yaml: the lease carries no workflow, so the worker runs
	// the flat RunnerRuntime path. stop() joins the worker, so both counts below
	// are taken after it has fully exited and any late report would already be
	// visible.
	stderr, stop := afStartWorker(t, env)
	t.Cleanup(func() { logWorkerStderrOnFailure(t, stderr) })

	project := env.CreateProject(t, "refactor b flat")
	storedTask := env.CreateTask(t, project, "requires a workflow", "LOCAL_WORKER_SUCCESS")
	refusal := e2eutil.ParseToolResult(t, env.MCP.CallTool("daemon", map[string]any{
		"action": "enqueue", "task_id": storedTask, "executor": "codex",
	}))
	if !refusal.IsError || len(refusal.Content) == 0 || !strings.Contains(refusal.Content[0].Text, "dispatch_workflow_required") {
		t.Fatalf("stored task without a workflow must be refused: %+v", refusal)
	}
	if status, exists := env.QueueStatus(t, storedTask); exists {
		t.Fatalf("refused stored task has queue status %q", status)
	}
	outcome := e2eutil.ToolObject(t, env.MCP.CallTool("daemon", map[string]any{
		"action": "enqueue", "project_id": project, "prompt": "LOCAL_WORKER_SUCCESS", "executor": "codex",
	}))
	if outcome["status"] != "enqueued" {
		t.Fatalf("flat prompt was not enqueued: %v", outcome)
	}
	task := e2eutil.StringField(t, outcome, "task_id")

	env.WaitForQueueStatus(t, task, "completed", e2eutil.WorkerTerminalTimeout)
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "completed" }, e2eutil.WorkerTerminalTimeout)
	stop()

	if got := countTerminalTransitions(t, env, task); got != 1 {
		t.Fatalf("flat runner terminal transitions = %d, want exactly 1", got)
	}
	if hasWorkflowEntry(t, env, task) {
		t.Fatal("flat prompt entered a workflow")
	}
	// One lease runs one engine execution: exactly one start/end pair.
	starts, ends := engineExecLog(t, env, task)
	if starts != 1 || ends != 1 {
		t.Fatalf("flat runner engine runs = %d start / %d end, want exactly 1 of each", starts, ends)
	}
}

// TestRefactorB_WorkflowRunnerExactlyOneTerminalReport — claim (b): the same
// one-report contract on the WorkflowRunner path.
func TestRefactorB_WorkflowRunnerExactlyOneTerminalReport(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	writeProcessFixture(t, env.Root, flatWorkflow)
	stderr, stop := afStartWorker(t, env)
	t.Cleanup(func() { logWorkerStderrOnFailure(t, stderr) })

	project := env.CreateProject(t, "refactor b workflow")
	task := env.CreateTask(t, project, "workflow one report", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")

	env.WaitForQueueStatus(t, task, "completed", e2eutil.WorkerTerminalTimeout)
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "checked" }, e2eutil.WorkerTerminalTimeout)
	stop()

	if got := countTerminalTransitions(t, env, task); got != 1 {
		t.Fatalf("workflow runner terminal transitions = %d, want exactly 1", got)
	}
	// Discriminating: only the WorkflowRunner writes a workflow-entry history
	// row. Without it this test would also pass on the flat path, proving
	// nothing about claim (b).
	if !hasWorkflowEntry(t, env, task) {
		t.Fatalf("no workflow-entry history row: the lease did not run the WorkflowRunner; history=%v", statusHistory(t, env, task))
	}
	starts, ends := engineExecLog(t, env, task)
	if starts != 1 || ends != 1 {
		t.Fatalf("workflow runner engine runs = %d start / %d end, want exactly 1 of each", starts, ends)
	}
}

// TestRefactorB_EscalationKeepsWorkspace — claim (c): an escalation ends the
// lease and keeps the workspace on disk for inspection.
func TestRefactorB_EscalationKeepsWorkspace(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	writeDeadjudge(t, env.Root, true)
	// A work-stage gate that always rejects; budget 0 so the rejection cannot
	// rerun and the workflow escalates on the first verdict.
	const workflow = `
process: {name: refactor-b-keep}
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
	writeProcessFixture(t, env.Root, workflow)

	project := env.CreateProject(t, "refactor b keep")
	task := env.CreateTask(t, project, "escalation keeps workspace", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")
	setRevisionBudget(t, env, task, 0)

	stderr, stop := afStartWorker(t, env)
	t.Cleanup(func() { logWorkerStderrOnFailure(t, stderr) })

	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	daemonDB := filepath.Join(env.Root, ".weft", "daemon.db")
	rows := e2eutil.AFWaitEscalations(t, daemonDB, task, 1)
	// Join the worker before the filesystem assertion so it cannot race the
	// runner's deferred cleanup.
	stop()
	if got := countTerminalTransitions(t, env, task); got != 1 {
		t.Fatalf("escalation terminal transitions = %d, want exactly 1", got)
	}
	e2eutil.AFPreservedWorkspace(t, rows[0].Path)
	if !e2eutil.AFWorkspaceExists(t, rows[0].Path) {
		t.Fatalf("escalation dropped the workspace %s", rows[0].Path)
	}
}

// TestRefactorB_AutoGateBudgetExhaustionOneEscalate — claim (d): budget
// exhaustion reached through the auto-gate rewind branch reports ONE Escalate
// and keeps the workspace. The unit analogue is
// core/worker.TestRunnerContract_Workflow_AutoGateRewind.
//
// What actually happens: the path is working -> bridge -> inspect; the stage
// "revising" is never visited before the auto gate fires. The auto gate bound
// on inspect -> done rejects, and continuing requires rewinding to the previous
// work state (revising), which needs a revision credit; with budget 0 the rewind
// exhausts the lease-wide budget => one Escalate naming the auto gate
// (remote_check). The synchronous revision-check binding on revising -> inspect
// is never reached on this run; it stays to mirror the unit fixture exactly, so
// the two fixtures describe the same process.
func TestRefactorB_AutoGateBudgetExhaustionOneEscalate(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	writeDeadjudge(t, env.Root, true)
	writeProcessFixture(t, env.Root, autoRewindWorkflow)

	project := env.CreateProject(t, "refactor b auto rewind")
	task := env.CreateTask(t, project, "auto rewind exhaustion", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")
	setRevisionBudget(t, env, task, 0)

	stderr, stop := afStartWorker(t, env)
	t.Cleanup(func() { logWorkerStderrOnFailure(t, stderr) })

	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	daemonDB := filepath.Join(env.Root, ".weft", "daemon.db")
	rows := e2eutil.AFWaitEscalations(t, daemonDB, task, 1)
	// Exactly one escalation, and it is the budget-escalation shape.
	if count, err := e2eutil.AFEscalationCount(daemonDB, task); err != nil || count != 1 {
		t.Fatalf("auto-rewind escalation rows = %d (err %v), want exactly 1", count, err)
	}
	// Prove this went through the AUTO-REWIND branch: the escalation names the
	// auto gate (remote_check), whose rejection forced the rewind that exhausted
	// the budget. A synchronous work-stage rejection would instead name the
	// revision-check binding.
	var metadata map[string]string
	if err := json.Unmarshal([]byte(rows[0].Metadata), &metadata); err != nil {
		t.Fatalf("decode escalation metadata %q: %v", rows[0].Metadata, err)
	}
	if metadata["gate_name"] != "remote_check" {
		t.Fatalf("escalation gate_name = %q, want remote_check (the auto-rewind gate), metadata=%s", metadata["gate_name"], rows[0].Metadata)
	}
	if !strings.Contains(rows[0].Question, "revision budget exhaustion") {
		t.Fatalf("escalation is not budget exhaustion: %s", rows[0].Question)
	}
	stop()
	if got := countTerminalTransitions(t, env, task); got != 1 {
		t.Fatalf("auto-rewind terminal transitions = %d, want exactly 1", got)
	}
	e2eutil.AFPreservedWorkspace(t, rows[0].Path)
	if !e2eutil.AFWorkspaceExists(t, rows[0].Path) {
		t.Fatalf("auto-rewind escalation dropped the workspace %s", rows[0].Path)
	}
}

// TestRefactorB_ProvisioningProjection — claim (e): the TaskContract-to-
// ProvisionOpts projection carried by the lease.
//
// It is asserted in-package, not through the worker, because no e2e seam can
// observe ProvisionOpts: the e2e worker is not a persistent_project shape, so
// provisionerForShape returns executor.NewTmpdirProvisioner(), which consumes
// only TaskID/RepoURL/Branch; and the managed (persistent_project) provisioner
// deliberately overrides opts.RepoURL from the worker's source root and REFUSES
// any lease Branch ("managed worktrees choose their own branch"), so no on-disk
// workspace can reflect the lease's repo/branch. The owning characterization
// tests are core/executor.TestRunnerContract_Runtime_ProvisioningProjection and
// _Workflow_ProvisioningProjection.
func TestRefactorB_ProvisioningProjection(t *testing.T) {
	lease := executor.TaskLease{
		TaskID:          "task-projection",
		LeaseToken:      "token-projection",
		LeaseGeneration: "gen-projection",
		Contract: executor.TaskContract{
			WorkspaceMode:   "worktree",
			RepoURL:         "https://example.invalid/repo.git",
			Branch:          "feature/branch",
			WorkspaceURI:    "s3://bucket/ws.tar",
			WorkspaceSHA256: "sha-ws",
			PatchURI:        "s3://bucket/patch.diff",
			PatchSHA256:     "sha-patch",
		},
	}
	got := executor.ProvisionOptsFromLease(lease)
	want := executor.ProvisionOpts{
		Lease:           executor.LeaseRef{Token: "token-projection", Generation: "gen-projection"},
		Mode:            executor.WorkspaceMode("worktree"),
		RepoURL:         "https://example.invalid/repo.git",
		Branch:          "feature/branch",
		TaskID:          "task-projection",
		WorkspaceURI:    "s3://bucket/ws.tar",
		WorkspaceSHA256: "sha-ws",
		PatchURI:        "s3://bucket/patch.diff",
		PatchSHA256:     "sha-patch",
	}
	if !got.Equal(want) {
		t.Fatalf("ProvisionOptsFromLease mismatch:\n got %+v\nwant %+v", got, want)
	}
}

// TestRefactorB_RefusedCombinedUpdateLeavesNoPartialWrite — claim (f): a
// combined tasks update that carries a data field AND an illegal status change
// is refused as a whole, leaving no partial write; a legal combined update
// applies both.
func TestRefactorB_RefusedCombinedUpdateLeavesNoPartialWrite(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)

	project := env.CreateProject(t, "refactor b atomic")
	task := env.CreateTask(t, project, "atomic combined update", "original description")
	readTask := func() map[string]any {
		t.Helper()
		return e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": task}))
	}
	before := readTask()

	// Illegal combined update: a title change plus todo -> completed, which is
	// not a legal transition and is unforced. The refusal must leave title,
	// status and updated_at untouched.
	refusal := env.MCP.CallTool("tasks", map[string]any{
		"action":  "update",
		"task_id": task,
		"name":    "changed title",
		"status":  "completed",
	})
	if result := e2eutil.ParseToolResult(t, refusal); !result.IsError {
		t.Fatalf("illegal combined update was admitted: %s", refusal)
	}
	after := readTask()
	if after["name"] != before["name"] || after["status"] != before["status"] || after["updated_at"] != before["updated_at"] {
		t.Fatalf("refused combined update wrote partially: before=%+v after=%+v", before, after)
	}

	// Positive control: an UNFORCED legal combined update must apply both a data
	// field and a status change. todo -> blocked is legal in the service state
	// machine and needs no claimant, so force is not required here.
	accepted := env.MCP.CallTool("tasks", map[string]any{
		"action":  "update",
		"task_id": task,
		"name":    "changed title",
		"status":  "blocked",
	})
	if result := e2eutil.ParseToolResult(t, accepted); result.IsError {
		t.Fatalf("legal unforced combined update refused: %s", accepted)
	}
	final := readTask()
	if final["name"] != "changed title" || final["status"] != "blocked" {
		t.Fatalf("legal unforced combined update did not apply both fields: %+v", final)
	}
}

// TestRefactorB_EngineFailureOneFailNoEscalation — claim (g): an ordinary
// engine failure reports ONE Fail, blocks the task and writes NO escalation row.
func TestRefactorB_EngineFailureOneFailNoEscalation(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	env.WriteSingleStageWorkflow(t)
	stderr, stop := afStartWorker(t, env)
	t.Cleanup(func() { logWorkerStderrOnFailure(t, stderr) })

	project := env.CreateProject(t, "refactor b engine failure")
	task := env.CreateTask(t, project, "engine failure", "LOCAL_WORKER_FAIL")
	env.EnqueueTask(t, task, "codex")

	env.WaitForQueueStatusIn(t, task, 15*time.Second, "leased", "failed")
	env.WaitForQueueStatus(t, task, "failed", e2eutil.WorkerTerminalTimeout)
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "blocked" }, e2eutil.WorkerTerminalTimeout)

	stop()
	if got := countFailDispositions(t, env, task); got != 1 {
		t.Fatalf("engine-failure Fail dispositions = %d, want exactly 1", got)
	}
	if count, err := e2eutil.AFEscalationCount(filepath.Join(env.Root, ".weft", "daemon.db"), task); err != nil || count != 0 {
		t.Fatalf("engine-failure escalation rows = %d (err %v), want 0", count, err)
	}
}

// logWorkerStderrOnFailure surfaces the worker's stderr tail when the test has
// already failed, so a red run is diagnosable without failing a green one on a
// missing log file.
func logWorkerStderrOnFailure(t *testing.T, path string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	stderr, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	t.Logf("worker stderr tail:\n%s", strings.Join(lines, "\n"))
}

// afStartWorker mirrors test/e2e/runtime.afStartWorker: boots the worker with
// the staged binary and returns its stderr log plus a stop function.
func afStartWorker(t *testing.T, env *e2eutil.LocalWorkerEnv) (string, func()) {
	t.Helper()
	return e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "afStartWorker"), env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue))
}
