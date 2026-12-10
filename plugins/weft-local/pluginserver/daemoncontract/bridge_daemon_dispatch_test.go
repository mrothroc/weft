package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	coreprocess "wefthq.dev/weft/core/process"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// The host* names below are aliases of the SHARED wire declarations in
// internal/daemon/daemonproto (Violation entries are the canonical neutral
// core/result.Violation) — the same structs the host client
// (internal/cli/daemon_transition_plugin_backend.go) and the plugin handler
// both compile against. The contract test (TestDispatchContract_*) asserts
// these shapes against LITERAL JSON key sets; do not edit those literals to
// make a test pass — a drift there is a cross-process protocol change, and
// the host client and plugin handler must move together.
type (
	hostTransitionSubject        = daemonproto.TransitionSubject
	hostEvaluateTransitionParams = daemonproto.EvaluateTransitionParams
	hostViolation                = coreresult.Violation
	hostEvaluateTransitionResult = daemonproto.EvaluateTransitionResult
)

// dispatchTestHarness owns a long-lived store + stdio session against a server
// that has the daemon dispatch handler registered. It builds on the shared
// daemonStdioSession (see daemon_stdio_harness_test.go).
type dispatchTestHarness struct {
	daemonStdioSession
}

func newDispatchTestHarness(t *testing.T) *dispatchTestHarness {
	t.Helper()
	return &dispatchTestHarness{
		daemonStdioSession: startDaemonStdioSession(t, pluginserver.RegisterDaemonDispatchHandlers),
	}
}

func (h *dispatchTestHarness) seedReleaseAndTask(t *testing.T, releaseStatus string) (taskID, releaseID string) {
	t.Helper()
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "dispatch-e2e"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	rel, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "rel-dispatch",
		Status:    releaseStatus,
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	// Create as todo — an in_progress task requires claimed_by (SQL CHECK
	// constraint). The preconditions read the status-log + review-result +
	// release rows (not the task's own status), and the handler reloads the
	// canonical row, so the seeded status is irrelevant to the checks.
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		ReleaseID: rel.ID,
		Title:     "design-required task",
		Priority:  "high",
		Status:    string(model.TaskStatusTodo),
	}, activeReleaseFixtureApproval(releaseStatus))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	return task.ID, rel.ID
}

// enterDesignPath records a status-log transition into needs_design so the
// approved_design_if_required precondition treats the task as design-bearing.
func (h *dispatchTestHarness) enterDesignPath(t *testing.T, taskID string) {
	t.Helper()
	if _, err := h.store.CreateStatusTransition(context.Background(), model.CreateStatusTransition{
		TaskID:     taskID,
		FromStatus: string(model.TaskStatusTodo),
		ToStatus:   string(model.TaskStatusNeedsDesign),
		Reason:     "test: enter design path",
	}); err != nil {
		t.Fatalf("record needs_design transition: %v", err)
	}
}

// approveDesign produces a structural receipt and independent attestation.
func (h *dispatchTestHarness) approveDesign(t *testing.T, taskID string) {
	t.Helper()
	base := service.NewTaskService(service.DepsFromFullStore(h.store))
	if _, err := base.TransitionTask(context.Background(), taskID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := attestWorkerDesign(t, h.store, base, taskID, "author"); err != nil {
		t.Fatal(err)
	}
}

func (h *dispatchTestHarness) evaluate(t *testing.T, params hostEvaluateTransitionParams) transport.Response {
	t.Helper()
	return h.Call("scheduler_evaluate_transition", params)
}

func decodeEvalResult(t *testing.T, resp transport.Response) hostEvaluateTransitionResult {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	var out hostEvaluateTransitionResult
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("decode evaluate result: %v", err)
	}
	return out
}

// TestSchedulerEvaluateTransition_DesignRequired_BlockedThenAllowed is THE
// behavioral proof of T1c: a scheduler-mode transition requiring an approved
// design is BLOCKED over the protocol when no approved design review exists, and
// ALLOWED once one is persisted — proving real store-backed precondition
// evaluation crosses the wire (no stub).
func TestSchedulerEvaluateTransition_DesignRequired_BlockedThenAllowed(t *testing.T) {
	t.Parallel()
	h := newDispatchTestHarness(t)
	taskID, _ := h.seedReleaseAndTask(t, "in_progress")
	h.enterDesignPath(t, taskID)

	params := hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "in_progress",
		To:          "completed",
		Checks:      []string{"approved_design_if_required"},
		Subject:     hostTransitionSubject{ID: taskID, Status: "in_progress"},
	}

	// BLOCKED: design path entered, no approved design review.
	blocked := decodeEvalResult(t, h.evaluate(t, params))
	if blocked.Allow {
		t.Fatal("expected allow=false (no approved design review), got allow=true")
	}
	if !blocked.PreconditionsChecked {
		t.Error("expected preconditions_checked=true")
	}
	if blocked.GatesChecked || blocked.EdgeChecked {
		t.Error("expected gates_checked=false and edge_checked=false (precondition-only)")
	}
	if len(blocked.Violations) == 0 {
		t.Error("expected a violation on denial")
	}
	if len(blocked.Checked) != 1 || blocked.Checked[0] != "approved_design_if_required" {
		t.Errorf("checked = %v, want [approved_design_if_required]", blocked.Checked)
	}

	// ALLOWED: persist an approved design review, re-evaluate.
	h.approveDesign(t, taskID)
	allowed := decodeEvalResult(t, h.evaluate(t, params))
	if !allowed.Allow {
		t.Fatalf("expected allow=true after approved design, got allow=false; reason: %s", allowed.Reason)
	}
	if len(allowed.Violations) != 0 {
		t.Errorf("expected no violations on allow, got %v", allowed.Violations)
	}
}

// TestSchedulerEvaluateTransition_ReleaseInProgress proves the second SDLC
// precondition (release_in_progress) is evaluated against the plugin's own
// canonical release row over the wire.
func TestSchedulerEvaluateTransition_ReleaseInProgress(t *testing.T) {
	t.Parallel()
	// Release NOT in_progress -> blocked.
	h := newDispatchTestHarness(t)
	taskID, _ := h.seedReleaseAndTask(t, "planned")
	params := hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "todo",
		To:          "in_progress",
		Checks:      []string{"release_in_progress"},
		Subject:     hostTransitionSubject{ID: taskID, Status: "todo"},
	}
	blocked := decodeEvalResult(t, h.evaluate(t, params))
	if blocked.Allow {
		t.Fatal("expected allow=false for non-in_progress release, got allow=true")
	}

	// Release in_progress -> allowed.
	h2 := newDispatchTestHarness(t)
	taskID2, _ := h2.seedReleaseAndTask(t, "in_progress")
	params.Subject = hostTransitionSubject{ID: taskID2, Status: "todo"}
	allowed := decodeEvalResult(t, h2.evaluate(t, params))
	if !allowed.Allow {
		t.Fatalf("expected allow=true for in_progress release, got allow=false; reason: %s", allowed.Reason)
	}
}

// TestSchedulerEvaluateTransition_UnknownPrecondition asserts a check the plugin
// does not register is a protocol error (config/contract mismatch), not a silent
// allow or deny.
func TestSchedulerEvaluateTransition_UnknownPrecondition(t *testing.T) {
	t.Parallel()
	h := newDispatchTestHarness(t)
	taskID, _ := h.seedReleaseAndTask(t, "in_progress")
	resp := h.evaluate(t, hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "in_progress",
		To:          "completed",
		Checks:      []string{"no_such_precondition"},
		Subject:     hostTransitionSubject{ID: taskID, Status: "in_progress"},
	})
	if resp.Error == nil || resp.Error.Code != "UNKNOWN_PRECONDITION" {
		t.Fatalf("unknown check = %+v, want UNKNOWN_PRECONDITION", resp.Error)
	}
}

// TestSchedulerEvaluateTransition_TaskNotFound asserts a missing subject yields
// NOT_FOUND.
func TestSchedulerEvaluateTransition_TaskNotFound(t *testing.T) {
	t.Parallel()
	h := newDispatchTestHarness(t)
	resp := h.evaluate(t, hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "in_progress",
		To:          "completed",
		Checks:      []string{"approved_design_if_required"},
		Subject:     hostTransitionSubject{ID: "does-not-exist", Status: "in_progress"},
	})
	if resp.Error == nil || resp.Error.Code != "NOT_FOUND" {
		t.Fatalf("missing task = %+v, want NOT_FOUND", resp.Error)
	}
}

// TestSchedulerEvaluateTransition_NoChecks asserts an empty check set allows the
// transition (the precondition step is a no-op).
func TestSchedulerEvaluateTransition_NoChecks(t *testing.T) {
	t.Parallel()
	h := newDispatchTestHarness(t)
	taskID, _ := h.seedReleaseAndTask(t, "in_progress")
	out := decodeEvalResult(t, h.evaluate(t, hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "todo",
		To:          "claimed",
		Checks:      nil,
		Subject:     hostTransitionSubject{ID: taskID, Status: "in_progress"},
	}))
	if !out.Allow {
		t.Fatalf("expected allow=true for no checks, got allow=false; reason: %s", out.Reason)
	}
}

// TestSchedulerEvaluateTransition_ClaimedToInProgress_RequiresApprovedDesign is
// THE proof that relocating the design check did not remove it: the check the
// dispatch/claim path stopped applying is still applied, unchanged, on the edge
// the process definition actually binds it to.
//
// The test is deliberately in two parts, because either half alone would be
// weak evidence:
//
//  1. It reads the SHIPPED software-engineering definition and asserts that
//     `approved_design_if_required` really is bound to {claimed -> in_progress}
//     and to NO claim edge into `claimed`. Without this, the second half would
//     only prove that a precondition I chose by hand does what its name says —
//     it would not prove the workflow places it on the implementation edge.
//  2. It then evaluates that exact edge over the real precondition protocol,
//     against the plugin's own store: a task that entered the design path with
//     no approved design review is REFUSED, and is ALLOWED only once an
//     approved design review is persisted.
//
// Together: a design-stage task may be claimed to WRITE the design, but it
// cannot cross into implementation until that design is approved.
func TestSchedulerEvaluateTransition_ClaimedToInProgress_RequiresApprovedDesign(t *testing.T) {
	t.Parallel()
	// (1) The binding is the workflow's, not the test's.
	definition, err := coreprocess.ParseProcessYAML(workflows.MustRead(model.TaskProcessName))
	if err != nil {
		t.Fatalf("parse %s workflow: %v", model.TaskProcessName, err)
	}
	boundToImplementationEdge := false
	for _, pc := range definition.Preconditions {
		if pc.Check != "approved_design_if_required" {
			continue
		}
		if pc.From == string(model.TaskStatusClaimed) && pc.To == string(model.TaskStatusInProgress) {
			boundToImplementationEdge = true
			continue
		}
		if pc.To == string(model.TaskStatusClaimed) {
			t.Errorf("approved_design_if_required is bound to a CLAIM edge %s->%s; "+
				"the design primer is the deliverable of the design stage, not a prerequisite for claiming it",
				pc.From, pc.To)
		}
	}
	if !boundToImplementationEdge {
		t.Fatalf("%s does not bind approved_design_if_required to claimed->in_progress; "+
			"the implementation edge is where the primer requirement lives", model.TaskProcessName)
	}

	// (2) That edge is genuinely enforced, store-backed, over the wire.
	h := newDispatchTestHarness(t)
	taskID, _ := h.seedReleaseAndTask(t, "in_progress")
	h.enterDesignPath(t, taskID)

	params := hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        string(model.TaskStatusClaimed),
		To:          string(model.TaskStatusInProgress),
		Checks:      []string{"approved_design_if_required"},
		Subject:     hostTransitionSubject{ID: taskID, Status: string(model.TaskStatusClaimed)},
	}

	blocked := decodeEvalResult(t, h.evaluate(t, params))
	if blocked.Allow {
		t.Fatal("claimed->in_progress was ALLOWED with no approved design review; " +
			"the implementation edge must still refuse a task that entered the design path")
	}
	if len(blocked.Violations) == 0 {
		t.Error("expected a violation on the refusal")
	}

	h.approveDesign(t, taskID)
	allowed := decodeEvalResult(t, h.evaluate(t, params))
	if !allowed.Allow {
		t.Fatalf("claimed->in_progress still refused after an approved design review; reason: %s", allowed.Reason)
	}
}

// seedTrainReleasesAndTask creates two releases in the same train (phase 1 and
// phase 2, both in_progress so release_in_progress is satisfied) and a task on
// the phase-2 release. Phase 1 is never deployed. It returns the phase-2 task
// ID plus both release IDs.
func (h *dispatchTestHarness) seedTrainReleasesAndTask(t *testing.T) (taskID, phase1ID, phase2ID string) {
	t.Helper()
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "train-e2e"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	rel1, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "train-phase-1",
		Status:    "in_progress",
		Labels:    []string{"train:foo", "phase:1"},
	})
	if err != nil {
		t.Fatalf("create phase-1 release: %v", err)
	}
	rel2, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "train-phase-2",
		Status:    "in_progress",
		Labels:    []string{"train:foo", "phase:2"},
	})
	if err != nil {
		t.Fatalf("create phase-2 release: %v", err)
	}
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		ReleaseID: rel2.ID,
		Title:     "phase-2 task",
		Priority:  "high",
		Status:    string(model.TaskStatusTodo),
	}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatalf("create phase-2 task: %v", err)
	}
	return task.ID, rel1.ID, rel2.ID
}

// TestSchedulerEvaluateTransition_LowerPhaseUndeployed_ClaimAllowed proves the
// scheduler path claims a task whose release sits behind an undeployed
// lower-phase sibling in the same train: train: and phase: labels group and
// number releases and block nothing (KB 17e65ab5). The checks are the ones the
// REAL bundled workflow binds to todo -> claimed, not a literal list, so a
// label-ordering binding reintroduced in the workflow turns this red.
// Red at 3ad4dca1f, where a label-ordering check refused.
func TestSchedulerEvaluateTransition_LowerPhaseUndeployed_ClaimAllowed(t *testing.T) {
	t.Parallel()
	h := newDispatchTestHarness(t)
	taskID, _, _ := h.seedTrainReleasesAndTask(t)

	definition, err := coreprocess.ParseProcessYAML(workflows.MustRead(model.TaskProcessName))
	if err != nil {
		t.Fatalf("parse %s workflow: %v", model.TaskProcessName, err)
	}
	checks := service.MatchingPreconditionChecks(definition.Preconditions, string(model.TaskStatusTodo), string(model.TaskStatusClaimed))
	if len(checks) == 0 {
		t.Fatal("the bundled workflow binds no check to todo -> claimed; this test would pass vacuously")
	}
	params := hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "todo",
		To:          "claimed",
		Checks:      checks,
		Subject:     hostTransitionSubject{ID: taskID, Status: "todo"},
	}
	got := decodeEvalResult(t, h.evaluate(t, params))
	if !got.Allow {
		t.Fatalf("claim behind an undeployed lower-phase release was refused over the scheduler (checks %v): %s", checks, got.Reason)
	}
	if !got.PreconditionsChecked {
		t.Error("expected preconditions_checked=true")
	}
	if len(got.Violations) != 0 {
		t.Errorf("expected no violations on allow, got %v", got.Violations)
	}
}
