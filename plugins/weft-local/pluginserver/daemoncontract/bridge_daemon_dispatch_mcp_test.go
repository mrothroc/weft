package daemoncontract_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/provenance"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestCompletionEvidenceQuestionReferencesFirstUse(t *testing.T) {
	const topic = "first-use-recipes"
	const heading = "Declare a repository verification command"
	h := newDispatchMCPTestHarness(t)
	var result struct {
		Question string `json:"completion_evidence_question"`
	}
	raw := mustDispatchMCPResult(t, h.Call(daemon.MethodTaskDispatchConfig, daemon.TaskDispatchConfigParams{}))
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"verification.commands", `(weft docs get --topic ` + topic + `)`, `"` + heading + `"`} {
		if !strings.Contains(result.Question, want) {
			t.Errorf("completion evidence question %q omits %q", result.Question, want)
		}
	}
}

type dispatchMCPTestHarness struct {
	daemonStdioSession
}

func newDispatchMCPTestHarness(t *testing.T) *dispatchMCPTestHarness {
	t.Helper()
	t.Setenv("WEFT_PLUGIN_CONFIG", "")
	return &dispatchMCPTestHarness{
		daemonStdioSession: startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
			return pluginserver.RegisterDaemonDispatchMCPHandlers(r, p)
		}),
	}
}

func (h *dispatchMCPTestHarness) seedTask(t *testing.T, name string, status model.TaskStatus) string {
	t.Helper()
	return h.seedTaskWithReleaseStatus(t, name, status, "in_progress")
}

// seedTaskWithReleaseStatus is seedTask with control over the owning release's
// status, so a test can exercise the release-in-progress branch. The project is
// created WITHOUT an explicit process_name on purpose: that is the production
// shape, and it exercises the process-definition lookup's fallback to the
// generated model.TaskProcessName.
func (h *dispatchMCPTestHarness) seedTaskWithReleaseStatus(t *testing.T, name string, status model.TaskStatus, releaseStatus string) string {
	t.Helper()
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "dispatch-mcp-" + name})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	rel, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "rel-" + name,
		Status:    releaseStatus,
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		ReleaseID: rel.ID,
		Title:     "task-" + name,
		Priority:  "high",
		Status:    string(status),
	}, activeReleaseFixtureApproval(releaseStatus))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	return task.ID
}

func mustDispatchMCPResult(t *testing.T, resp transport.Response) json.RawMessage {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result
}

// TestDaemonDispatchMCP_PrerequisiteCheck_DesignStageDispatchable is the
// WIRING assertion for the definition-driven prerequisite policy, and the
// regression test for the dispatch outage it fixes.
//
// It runs the REAL daemon prerequisite_check method over the stdio protocol
// against the production backend built by RegisterDaemonDispatchMCPHandlers —
// the exact path `weft tasks dispatch` takes. That matters because
// SDLCPrerequisitePolicy fails CLOSED when no process-definition lookup is
// wired: a policy-level unit test with a hand-supplied lookup passes whether or
// not bridge_daemon_dispatch_mcp.go actually wires one. Only an end-to-end
// check through the real construction site can tell those apart, and this test
// is the one that would go red if the wiring were dropped.
//
// The task's project carries no explicit process_name, so the lookup exercises
// the production fallback to the generated model.TaskProcessName
// ("software-engineering"), whose needs_design state declares
// `claimable: true` + `executor_action: design`.
//
// Both halves of the result are asserted deliberately:
//   - may_begin=true — the executor is being dispatched TO WRITE the design;
//     the approved-design precondition belongs to claimed->in_progress (see
//     TestSchedulerEvaluateTransition_ClaimedToInProgress_RequiresApprovedDesign),
//     not to this claim.
//   - required_primers STILL reports design/approved — daemon dispatch renders
//     this list in operator diagnostics, so a "fix" that emptied it would
//     silently weaken the live prerequisite surface.
//
// This test previously asserted may_begin=false, encoding the defect.
func TestDaemonDispatchMCP_PrerequisiteCheck_DesignStageDispatchable(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	taskID := h.seedTask(t, "needs-design", model.TaskStatusNeedsDesign)

	var allowed daemon.PrerequisiteCheckResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemon.MethodPrerequisiteCheck, daemon.PrerequisiteCheckParams{TaskID: taskID})), &allowed); err != nil {
		t.Fatalf("decode prerequisite result: %v", err)
	}
	if !allowed.MayBegin {
		t.Fatalf("prerequisite_check for a needs_design task returned may_begin=false (reason: %s); "+
			"the design stage is claimable in the process definition and must be dispatchable", allowed.Reason)
	}
	if allowed.Reason != "" {
		t.Errorf("reason = %q, want empty on the allow path", allowed.Reason)
	}
	if len(allowed.RequiredPrimers) != 1 ||
		allowed.RequiredPrimers[0] != (daemon.PrimerRefWire{Type: "design", State: "approved"}) {
		t.Fatalf("required primers = %+v, want [design/approved] to remain reported on the allow path",
			allowed.RequiredPrimers)
	}

	// force=true remains an unconditional bypass and reports no primers.
	var forced daemon.PrerequisiteCheckResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemon.MethodPrerequisiteCheck, daemon.PrerequisiteCheckParams{TaskID: taskID, Force: true})), &forced); err != nil {
		t.Fatalf("decode forced prerequisite result: %v", err)
	}
	if !forced.MayBegin {
		t.Fatalf("force prerequisite_check returned may_begin=false; reason: %s", forced.Reason)
	}
}

// TestDaemonDispatchMCP_PrerequisiteCheck_ReleaseNotInProgressStillBlocks pins
// that relocating the design check did NOT disarm the sibling
// release-in-progress rejection on the same code path: a design-stage task
// bound to a release that is not in_progress is still refused, and the refusal
// still carries the required primers.
func TestDaemonDispatchMCP_PrerequisiteCheck_ReleaseNotInProgressStillBlocks(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	taskID := h.seedTaskWithReleaseStatus(t, "planned-release", model.TaskStatusNeedsDesign, "planned")

	var blocked daemon.PrerequisiteCheckResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemon.MethodPrerequisiteCheck, daemon.PrerequisiteCheckParams{TaskID: taskID})), &blocked); err != nil {
		t.Fatalf("decode prerequisite result: %v", err)
	}
	if blocked.MayBegin {
		t.Fatal("prerequisite_check returned may_begin=true for a task on a non-in_progress release")
	}
	if blocked.Reason == "" {
		t.Fatal("release-in-progress rejection returned an empty reason")
	}
	if len(blocked.RequiredPrimers) != 1 ||
		blocked.RequiredPrimers[0] != (daemon.PrimerRefWire{Type: "design", State: "approved"}) {
		t.Fatalf("required primers = %+v, want [design/approved] preserved through the release rejection",
			blocked.RequiredPrimers)
	}
}

func TestDaemonDispatchMCP_TaskCreateRoutesThroughTaskService(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "dispatch-mcp-create"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	var result daemon.TaskCreateResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemon.MethodTaskCreate, daemon.TaskCreateParams{
			ContainerID: proj.ID,
			Title:       "adhoc prompt",
			Description: "full adhoc prompt",
			Priority:    "medium",
		})), &result); err != nil {
		t.Fatalf("decode task_create result: %v", err)
	}
	if result.TaskID == "" {
		t.Fatal("task_create returned empty task_id")
	}
	task, err := h.taskSvc.Get(context.Background(), result.TaskID)
	if err != nil {
		t.Fatalf("get created task: %v", err)
	}
	if task.ProjectID != proj.ID {
		t.Fatalf("project_id = %q, want %q", task.ProjectID, proj.ID)
	}
	if task.Title != "adhoc prompt" {
		t.Fatalf("title = %q, want adhoc prompt", task.Title)
	}
	if task.Description != "full adhoc prompt" {
		t.Fatalf("description = %q, want full adhoc prompt", task.Description)
	}
	if task.Priority != "medium" {
		t.Fatalf("priority = %q, want medium", task.Priority)
	}
}

func TestDaemonDispatchMCP_ReopenRejectsEmptyClaimant(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	taskID := h.seedTask(t, "empty-claimant", model.TaskStatusEscalated)

	resp := h.Call(daemon.MethodTaskReopenForRedispatch, daemon.TaskReopenForRedispatchParams{
		TaskID: taskID,
		Reason: "redispatch",
	})
	if resp.Error == nil {
		t.Fatal("task_reopen_for_redispatch with empty claimant succeeded; want INVALID_PARAMS")
	}
	if resp.Error.Code != "INVALID_PARAMS" {
		t.Fatalf("error code = %s, want INVALID_PARAMS", resp.Error.Code)
	}
}

func TestDaemonDispatchMCP_RetiredReopenCannotReachTaskService(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	taskID := h.seedTask(t, "reopen", model.TaskStatusEscalated)

	resp := h.Call(daemon.MethodTaskReopenForRedispatch, daemon.TaskReopenForRedispatchParams{
		TaskID:   taskID,
		Reason:   "redispatch",
		Claimant: "daemon",
	})
	if resp.Error == nil || resp.Error.Code != "METHOD_NOT_SUPPORTED" || resp.Error.ErrorKind() != daemonproto.ErrorKindLifecycleRequired {
		t.Fatalf("retired reopen reached service: %v", resp.Error)
	}
	task, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get reopened task: %v", err)
	}
	if task.Status != model.TaskStatusEscalated || task.ClaimedBy != "" {
		t.Fatal("retired reopen mutated task")
	}

}

func TestDaemonDispatchMCP_ReopenOwnerInvariantFailureIsProtocolError(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	taskID := h.seedTask(t, "owner-failure", model.TaskStatusEscalated)

	resp := h.Call(daemon.MethodTaskReopenForRedispatch, daemon.TaskReopenForRedispatchParams{
		TaskID:   taskID,
		Reason:   "redispatch",
		Claimant: "   ",
	})
	if resp.Error == nil {
		t.Fatal("task_reopen_for_redispatch with blank claimant succeeded; want protocol error from TaskService/storage invariant")
	}
	task, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task after failed reopen: %v", err)
	}
	if task.Status == model.TaskStatusInProgress {
		t.Fatal("task moved to in_progress despite owner invariant failure")
	}
}

func TestDaemonDispatchMCP_ActiveProvenanceNoActiveSession(t *testing.T) {
	h := newDispatchMCPTestHarness(t)

	var result daemon.ActiveProvenanceResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemon.MethodActiveProvenance, daemon.ActiveProvenanceParams{RepoRoot: "/repo"})), &result); err != nil {
		t.Fatalf("decode active provenance result: %v", err)
	}
	if result.PolicyOwner != "weft-local" {
		t.Fatalf("policy_owner = %q, want weft-local", result.PolicyOwner)
	}
	if len(result.Statuses) != 1 {
		t.Fatalf("statuses length = %d, want 1", len(result.Statuses))
	}
	if result.Statuses[0].PrimerStatus != provenance.PrimerStatusNoActiveSession {
		t.Fatalf("primer_status = %q, want %q", result.Statuses[0].PrimerStatus, provenance.PrimerStatusNoActiveSession)
	}
}

func TestDaemonDispatchMCP_ActiveProvenanceReturnsActiveSession(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "dispatch-mcp-provenance"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	rel, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "rel-provenance",
		Status:    "in_progress",
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	session, err := h.store.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID:        "daemon:enqueue",
		ReleaseID:      rel.ID,
		RepoRoot:       "/repo",
		BaselineGitSHA: "abc123",
	})
	if err != nil {
		t.Fatalf("begin work session: %v", err)
	}

	var result daemon.ActiveProvenanceResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemon.MethodActiveProvenance, daemon.ActiveProvenanceParams{RepoRoot: "/repo"})), &result); err != nil {
		t.Fatalf("decode active provenance result: %v", err)
	}
	if result.PolicyOwner != "weft-local" {
		t.Fatalf("policy_owner = %q, want weft-local", result.PolicyOwner)
	}
	if len(result.Statuses) != 1 {
		t.Fatalf("statuses length = %d, want 1", len(result.Statuses))
	}
	row := result.Statuses[0]
	if row.ActiveSessionID != session.ID {
		t.Fatalf("active_session_id = %q, want %q", row.ActiveSessionID, session.ID)
	}
	if row.ReleaseID != rel.ID {
		t.Fatalf("release_id = %q, want %q", row.ReleaseID, rel.ID)
	}
	if row.PrimerStatus != provenance.PrimerStatusOK {
		t.Fatalf("primer_status = %q, want %q", row.PrimerStatus, provenance.PrimerStatusOK)
	}
	if row.PolicyOwner != "weft-local" {
		t.Fatalf("row policy_owner = %q, want weft-local", row.PolicyOwner)
	}
}
