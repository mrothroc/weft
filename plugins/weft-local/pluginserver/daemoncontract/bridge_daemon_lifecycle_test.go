package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

// The host* names below are aliases of the SHARED wire declarations in
// internal/daemon/daemonproto — the same structs the host client
// (internal/cli/daemon_lifecycle_plugin_backend.go) and the plugin handlers
// both compile against. The contract tests assert these shapes against
// LITERAL JSON key sets; do not edit those literals to make a test pass — a
// drift there is a cross-process protocol change, and the host client and
// plugin handlers must move together.
type (
	hostTaskIDParams               = daemonproto.TaskIDParams
	hostTaskCompleteParams         = daemonproto.TaskCompleteParams
	hostTaskFailParams             = daemonproto.TaskFailParams
	hostTaskLogProgressParams      = daemonproto.TaskLogProgressParams
	hostTaskCreateEscalationParams = daemonproto.TaskCreateEscalationParams
	hostTaskListTimedOutParams     = daemonproto.TaskListTimedOutParams
	hostTaskListTimedOutResult     = daemonproto.TaskListTimedOutResult
	hostWorkSessionBeginParams     = daemonproto.WorkSessionBeginParams
	hostWorkSessionBeginResult     = daemonproto.WorkSessionBeginResult
	hostWorkSessionEndParams       = daemonproto.WorkSessionEndParams
)

// lifecycleTestHarness owns a long-lived store + a stdio session against a server
// that has the daemon lifecycle handlers registered. It builds on the shared
// daemonStdioSession (daemon_stdio_harness_test.go).
type lifecycleTestHarness struct {
	daemonStdioSession
}

func newLifecycleTestHarness(t *testing.T) *lifecycleTestHarness {
	t.Helper()
	return &lifecycleTestHarness{
		daemonStdioSession: startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
			a, e := pluginserver.RegisterDaemonLifecycleHandlers(r, p)
			if e != nil {
				return nil, e
			}
			b, e := pluginserver.RegisterDaemonSchedulerHandlers(r, p)
			return append(a, b...), e
		}),
	}
}

func (h *lifecycleTestHarness) seedReleaseTask(name, priority string) (taskID string) {
	h.T.Helper()
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "lifecycle-e2e-" + name})
	if err != nil {
		h.T.Fatalf("create project: %v", err)
	}
	rel, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "rel-" + name,
		Status:    "in_progress",
	})
	if err != nil {
		h.T.Fatalf("create release: %v", err)
	}
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		ReleaseID: rel.ID,
		Title:     "task-" + name,
		Priority:  priority,
		Status:    string(model.TaskStatusTodo),
	}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		h.T.Fatalf("create task: %v", err)
	}
	return task.ID
}

func mustLifecycleNull(t *testing.T, resp transport.Response) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if len(resp.Result) != 0 && string(resp.Result) != "null" {
		t.Fatalf("result = %s, want null", resp.Result)
	}
}

// TestDaemonLifecycle_E2E_ReleaseOnTimeout is acceptance case 1: a claimed task,
// released via task_release_claim, returns to claimable (status todo, owner
// cleared) — mirroring the timeout detector's onTimeout -> Claimer.Release path.
func TestDaemonLifecycle_E2E_ReleaseOnTimeout(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("release", "high")

	if _, err := h.taskSvc.Claim(context.Background(), taskID, "daemon"); err != nil {
		t.Fatalf("claim task: %v", err)
	}

	mustLifecycleNull(t, h.Call("task_release_claim", hostTaskIDParams{TaskID: taskID}))

	final, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if final.Status != model.TaskStatusTodo {
		t.Fatalf("released task status = %q, want %q (claimable)", final.Status, model.TaskStatusTodo)
	}
	if final.ClaimedBy != "" {
		t.Fatalf("released task ClaimedBy = %q, want empty", final.ClaimedBy)
	}

	// Releasing an unclaimed task is a benign no-op success (mirrors in-process
	// daemonTaskClaimer.Release).
	mustLifecycleNull(t, h.Call("task_release_claim", hostTaskIDParams{TaskID: taskID}))
}

// TestDaemonLifecycle_E2E_GateEnforcedCompleteBlocked is acceptance case 2:
// task_complete on a task that is NOT in a completable state (todo, unclaimed)
// is BLOCKED by the gate-enforcing TaskService and the task is NOT completed.
// This proves the wire path routes through service.TaskService (which validates
// status/owner) and does NOT bypass it via raw storage.update_lifecycle.
func TestDaemonLifecycle_E2E_GateEnforcedCompleteBlocked(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("gate", "high")

	resp := h.Call("task_complete", hostTaskCompleteParams{TaskID: taskID, Summary: "should be blocked"})
	if resp.Error == nil {
		t.Fatal("task_complete on an unclaimed todo task succeeded; gate-enforcing TaskService must block it")
	}

	final, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if final.Status == model.TaskStatusCompleted {
		t.Fatal("task was completed despite the gate block — wire path bypassed the gate-enforcing TaskService")
	}
}

// TestDaemonLifecycle_E2E_CompleteSucceedsWhenClaimed is the positive control for
// case 2: a properly claimed task completes through the gate-enforcing service.
func TestDaemonLifecycle_E2E_CompleteSucceedsWhenClaimed(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("complete", "high")
	a := h.schedulerGrant(taskID)

	if old := h.Call("task_complete", hostTaskCompleteParams{TaskID: taskID, Summary: "done"}); old.Error == nil {
		t.Fatal("legacy task-ID terminal admitted")
	}
	if err := h.applyScheduler(a, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: schedulerWirePtr("fixture")}); err != nil {
		t.Fatal(err)
	}
	if err := h.applyScheduler(a, daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: schedulerWirePtr("done")}); err != nil {
		t.Fatal(err)
	}

	final, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if final.Status != model.TaskStatusCompleted {
		t.Fatalf("completed task status = %q, want completed", final.Status)
	}
}

// TestDaemonLifecycle_E2E_CreateEscalation is acceptance case 3: task_create_escalation
// persists an escalation row. We assert the call succeeds (the row lands in the
// lazily-opened .weft/daemon.db) and that fail/pause also route through the
// gate-enforcing service for the escalation flow.
func TestDaemonLifecycle_E2E_CreateEscalation(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("escalate", "high")
	a := h.schedulerGrant(taskID)

	if old := h.Call("task_pause", hostTaskIDParams{TaskID: taskID}); old.Error == nil {
		t.Fatal("legacy task-ID pause admitted")
	}
	if err := h.applyScheduler(a, daemonproto.SchedulerLifecycleCommand{Kind: "escalate", Event: &coreexec.EscalationEvent{TaskID: taskID, Question: "needs human input?", Options: []string{"investigate manually"}}}); err != nil {
		t.Fatal(err)
	}

	final, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if final.Status != model.TaskStatusEscalated {
		t.Fatalf("paused task status = %q, want escalated (Pause->Escalate semantics)", final.Status)
	}
}

// TestDaemonLifecycle_E2E_ListTimedOut is acceptance case 4: task_list_timed_out
// returns tasks claimed before the cutoff that are still claimed.
func TestDaemonLifecycle_E2E_ListTimedOut(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	a := h.seedReleaseTask("timeout-a", "high")
	b := h.seedReleaseTask("timeout-b", "high")
	c := h.seedReleaseTask("timeout-c-unclaimed", "high")

	if _, err := h.taskSvc.Claim(context.Background(), a, "daemon"); err != nil {
		t.Fatalf("claim a: %v", err)
	}
	if _, err := h.taskSvc.Claim(context.Background(), b, "daemon"); err != nil {
		t.Fatalf("claim b: %v", err)
	}
	// c is left unclaimed — must NOT appear in the timed-out list.

	// Cutoff in the future so both freshly-claimed tasks count as "claimed before".
	cutoff := time.Now().Add(time.Hour)
	var res hostTaskListTimedOutResult
	if err := json.Unmarshal(mustLifecycleResult(t, h.Call("task_list_timed_out",
		hostTaskListTimedOutParams{ClaimedBefore: cutoff})), &res); err != nil {
		t.Fatalf("decode timed-out result: %v", err)
	}

	if !containsID(res.TaskIDs, a) || !containsID(res.TaskIDs, b) {
		t.Fatalf("timed-out ids = %v, want to contain both a=%s and b=%s", res.TaskIDs, a, b)
	}
	if containsID(res.TaskIDs, c) {
		t.Fatalf("timed-out ids = %v, must NOT contain unclaimed c=%s", res.TaskIDs, c)
	}
}

// TestDaemonLifecycle_E2E_WorkSession exercises begin/end work-session over the
// wire: begin returns a session id, a second begin RESUMES the same id
// (idempotent BeginOrResume), and end closes it.
func TestDaemonLifecycle_E2E_WorkSession(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("worksession", "high")

	begin := requireWorkSessionBeginProvenance(t, mustLifecycleResult(t, h.Call("work_session_begin",
		hostWorkSessionBeginParams{TaskID: taskID, ExecutorName: "claude", RepoRoot: "/tmp/repo"})), false)
	if begin.SessionID == "" {
		t.Fatal("work_session_begin returned empty session_id")
	}
	legacySession, err := h.store.GetWorkSession(context.Background(), begin.SessionID)
	if err != nil {
		t.Fatalf("get legacy session: %v", err)
	}
	if legacySession.AgentID != "daemon:worker" {
		t.Fatalf("legacy session agent_id = %q, want daemon:worker", legacySession.AgentID)
	}
	if legacySession.ExecutionSource != "daemon.worker" {
		t.Fatalf("legacy session execution_source = %q, want daemon.worker", legacySession.ExecutionSource)
	}
	if legacySession.Metadata["executor"] != "claude" {
		t.Fatalf("legacy session metadata.executor = %q, want claude", legacySession.Metadata["executor"])
	}

	// Second begin for the same agent+task resumes the same session (idempotent).
	resume := requireWorkSessionBeginProvenance(t, mustLifecycleResult(t, h.Call("work_session_begin",
		hostWorkSessionBeginParams{TaskID: taskID, ExecutorName: "claude", RepoRoot: "/tmp/repo"})), true)
	if resume.SessionID != begin.SessionID {
		t.Fatalf("resume session id = %q, want same as begin %q (BeginOrResume idempotency)", resume.SessionID, begin.SessionID)
	}

	task, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task for release id: %v", err)
	}
	mustLifecycleNull(t, h.Call("work_session_end", hostWorkSessionEndParams{SessionID: begin.SessionID, Status: "ended"}))
	mcpBegin := requireWorkSessionBeginProvenance(t, mustLifecycleResult(t, h.Call("work_session_begin",
		hostWorkSessionBeginParams{
			TaskID:          taskID,
			ExecutorName:    "codex",
			RepoRoot:        "/tmp/repo",
			AgentID:         "manual-agent",
			ExecutionSource: "manual",
			ReleaseID:       task.ReleaseID,
			Metadata:        map[string]string{"mode": "mcp"},
		})), false)
	if mcpBegin.SessionID == "" || mcpBegin.SessionID == begin.SessionID {
		t.Fatalf("MCP begin session_id = %q, want non-empty distinct from legacy %q", mcpBegin.SessionID, begin.SessionID)
	}
	mcpSession, err := h.store.GetWorkSession(context.Background(), mcpBegin.SessionID)
	if err != nil {
		t.Fatalf("get MCP session: %v", err)
	}
	if mcpSession.AgentID != "manual-agent" {
		t.Fatalf("MCP session agent_id = %q, want manual-agent", mcpSession.AgentID)
	}
	if mcpSession.ExecutionSource != "manual" {
		t.Fatalf("MCP session execution_source = %q, want manual", mcpSession.ExecutionSource)
	}
	if mcpSession.ReleaseID != task.ReleaseID {
		t.Fatalf("MCP session release_id = %q, want %q", mcpSession.ReleaseID, task.ReleaseID)
	}
	if mcpSession.Metadata["mode"] != "mcp" {
		t.Fatalf("MCP session metadata.mode = %q, want mcp", mcpSession.Metadata["mode"])
	}

	mustLifecycleNull(t, h.Call("work_session_end", hostWorkSessionEndParams{SessionID: begin.SessionID, Status: "ended"}))
	mustLifecycleNull(t, h.Call("work_session_end", hostWorkSessionEndParams{SessionID: mcpBegin.SessionID, Status: "abandoned"}))

	// Ending an empty session id is a benign no-op.
	mustLifecycleNull(t, h.Call("work_session_end", hostWorkSessionEndParams{SessionID: "", Status: "ended"}))
}

func requireWorkSessionBeginProvenance(t *testing.T, raw json.RawMessage, want bool) hostWorkSessionBeginResult {
	t.Helper()
	result, err := daemonproto.DecodeWorkSessionBeginResult(raw)
	if err != nil {
		t.Fatalf("decode begin: %v", err)
	}
	if result.Resumed == nil || *result.Resumed != want {
		t.Errorf("work_session_begin reply %s, want resumed=%t", raw, want)
	}
	return result
}

// TestDaemonLifecycle_Fail_TransitionsTask asserts task_fail routes through the
// gate-enforcing TaskService (Fail -> Block semantics in local mode).
func TestDaemonLifecycle_Fail_TransitionsTask(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("fail", "high")
	a := h.schedulerGrant(taskID)

	if err := h.applyScheduler(a, daemonproto.SchedulerLifecycleCommand{Kind: "fail", Reason: schedulerWirePtr("boom")}); err != nil {
		t.Fatal(err)
	}

	final, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if final.Status != model.TaskStatusBlocked {
		t.Fatalf("failed task status = %q, want blocked (Fail->Block semantics)", final.Status)
	}
}

// TestDaemonLifecycle_LogProgress_Succeeds asserts task_log_progress routes
// through the gate-enforcing TaskService for an in-progress task.
func TestDaemonLifecycle_LogProgress_Succeeds(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("progress", "high")
	a := h.schedulerGrant(taskID)

	if err := h.applyScheduler(a, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: schedulerWirePtr(42), Notes: schedulerWirePtr("halfway")}); err != nil {
		t.Fatal(err)
	}
}

func mustLifecycleResult(t *testing.T, resp transport.Response) json.RawMessage {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result
}

func (h *lifecycleTestHarness) schedulerGrant(task string) daemonproto.SchedulerAcquisition {
	h.T.Helper()
	row, e := h.store.GetTask(context.Background(), task)
	if e != nil {
		h.T.Fatal(e)
	}
	w := decodeLease(h.T, h.Call(daemonproto.MethodSchedulerLease, daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{row.ReleaseID}}}))
	if w.Item.Key != task {
		h.T.Fatal("scheduler granted another task")
	}
	return w.Acquisition
}
