package mcp_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func startStateTextHasAll(haystack string, needles ...string) bool {
	for _, n := range needles {
		if !strings.Contains(haystack, n) {
			return false
		}
	}
	return true
}

// This file is the AC1b evidence for the ENQUEUE path: the host's own
// status-to-state matching is gone, and the start state on the lease is
// whatever the plugin answered (ADR 0015).
//
// The discriminating property every case here depends on: the task status is a
// string that DOES name a state in the resolved definition. Under the deleted
// host inference that status would have been copied onto the lease. So any case
// whose lease carries something else proves the host did not consult its own
// matching; and any case that refuses proves the host did not silently fall
// back to it.

func startStatePluginTool(t *testing.T, enqueuer *mockEnqueuer, status string, resolver mcp.WorkflowStartStateResolver) *mcp.DaemonTool {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{status: status},
	}
	return mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            newForeignVocabResolver(t),
		PrerequisitePolicy:         allowPrerequisitePolicy,
		WorkflowStartStateResolver: resolver,
	})
}

// TestEnqueue_PluginAnswerBeatsTaskStatus is the load-bearing arm. The status
// "processing" names a real state in simple-pipeline, and the plugin answers a
// DIFFERENT real state, "pending". The two code paths therefore disagree, and
// the lease can only carry one of them.
func TestEnqueue_PluginAnswerBeatsTaskStatus(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "pending",
		Source:      daemonproto.WorkflowStartSourceInitial,
		ProcessName: "simple-pipeline",
	}}
	tool := startStatePluginTool(t, enqueuer, "processing", fake)

	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "plugin-answer-1",
		"workflow": "simple-pipeline",
	})
	if result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}

	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected Workflow in enqueue request, got nil")
	}
	got := enqueuer.lastReq.Workflow.StartState
	if got == "processing" {
		t.Fatal(`StartState = "processing": the host matched the task status against def.States itself. ADR 0015 deleted that inference; the start state must be the plugin's answer`)
	}
	if got != "pending" {
		t.Errorf("StartState = %q, want %q (the plugin's answer)", got, "pending")
	}

	if fake.calls != 1 {
		t.Errorf("resolver calls = %d, want 1", fake.calls)
	}
	if fake.lastReq.Status == nil {
		t.Fatal("Status was nil: absent and empty are different questions on this protocol, and the host had a status to send")
	}
	if *fake.lastReq.Status != "processing" {
		t.Errorf("forwarded Status = %q, want %q", *fake.lastReq.Status, "processing")
	}
	if fake.lastReq.RecordedState != nil {
		t.Errorf("RecordedState = %q, want nil: enqueue has no prior escalation state", *fake.lastReq.RecordedState)
	}
	if fake.lastReq.TaskID != "plugin-answer-1" {
		t.Errorf("TaskID = %q, want %q", fake.lastReq.TaskID, "plugin-answer-1")
	}
}

// TestEnqueue_PluginDeclineRefusesEnqueue: the status names a real state, so the
// deleted host inference would have started there. A decline must refuse
// instead, and must submit nothing.
func TestEnqueue_PluginDeclineRefusesEnqueue(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{err: &transport.ProtocolError{
		Code:    daemonproto.CodeWorkflowStartDeclined,
		Message: "status is not owned by this plugin",
		Details: map[string]any{
			daemonproto.ErrorKindDetailKey: daemonproto.ErrorKindWorkflowStartDeclined,
		},
	}}
	tool := startStatePluginTool(t, enqueuer, "processing", fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "plugin-decline-1",
		"executor": "test-exec",
		"workflow": "simple-pipeline",
	})
	if !result.IsError {
		t.Fatalf("expected the decline to refuse the enqueue; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !startStateTextHasAll(text, "workflow_start_state declined", "plugin-decline-1") {
		t.Errorf("error %q must name the decline and the task", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the decline", enqueuer.lastReq.TaskID)
	}
}

// TestEnqueue_MethodAbsentRefusesWithNoFallback: ADR 0015 declares no
// compatibility window. A plugin predating the method fails the enqueue; it
// does not get the old hint back.
func TestEnqueue_MethodAbsentRefusesWithNoFallback(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{err: &transport.ProtocolError{
		Code:    "NOT_FOUND",
		Message: "no handler for workflow_start_state",
		Details: map[string]any{
			daemonproto.ErrorKindDetailKey: daemonproto.ErrorKindMethodNotFound,
		},
	}}
	tool := startStatePluginTool(t, enqueuer, "processing", fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "method-absent-1",
		"executor": "test-exec",
		"workflow": "simple-pipeline",
	})
	if !result.IsError {
		t.Fatalf("expected a missing method to refuse the enqueue; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !startStateTextHasAll(text, "does not implement workflow_start_state", "no fallback is applied") {
		t.Errorf("error %q must disclose the missing method and that no fallback was applied", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the missing method", enqueuer.lastReq.TaskID)
	}
}

// TestEnqueue_BareNotFoundIsNotMethodAbsent is the near-miss control for the
// case above. This protocol uses NOT_FOUND for a MISSING TASK as well, so a
// bare NOT_FOUND must still refuse, but must not be reported as a plugin that
// lacks the method.
func TestEnqueue_BareNotFoundIsNotMethodAbsent(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{err: &transport.ProtocolError{
		Code:    "NOT_FOUND",
		Message: "task not found",
	}}
	tool := startStatePluginTool(t, enqueuer, "processing", fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "bare-notfound-1",
		"executor": "test-exec",
		"workflow": "simple-pipeline",
	})
	if !result.IsError {
		t.Fatalf("expected a bare NOT_FOUND to refuse the enqueue; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if strings.Contains(text, "does not implement workflow_start_state") {
		t.Errorf("error %q classified a bare NOT_FOUND as a missing method; this protocol also uses NOT_FOUND for a missing task", text)
	}
	if !strings.Contains(text, "bare-notfound-1") {
		t.Errorf("error %q must name the task", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the failure", enqueuer.lastReq.TaskID)
	}
}

// TestEnqueue_AdhocPromptNeverAsks: the adhoc-prompt path never read a task
// status, so there is nothing to ask about. ADR 0015 is explicit that "no
// plugin" and "adhoc prompt" are not the same case.
func TestEnqueue_AdhocPromptNeverAsks(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{StartState: "processing"}}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		ProcessResolver:            newForeignVocabResolver(t),
		WorkflowStartStateResolver: fake,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor":   "test-exec",
		"action":     "enqueue",
		"prompt":     "do the thing",
		"project_id": "test-project",
		"workflow":   "simple-pipeline",
	})
	if result.IsError {
		t.Fatalf("adhoc enqueue returned error: %s", daemonResultText(t, result))
	}
	if fake.calls != 0 {
		t.Errorf("resolver calls = %d, want 0: the adhoc path has no task status to ask about", fake.calls)
	}
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected Workflow in enqueue request, got nil")
	}
	if enqueuer.lastReq.Workflow.StartState != "pending" {
		t.Errorf("StartState = %q, want the definition initial %q", enqueuer.lastReq.Workflow.StartState, "pending")
	}
}

// TestEnqueue_NoDaemonOwner_WorkflowFileStartsAtInitial is ADR 0015's
// "No daemon owner" arm: a nil DispatchLifecycle is the no-SDLC-plugin runtime.
// Do not ask, do not match status, do not refuse the enqueue. A resolved
// workflow file starts at its own initial state, which is a workflow-file fact
// the host already owns.
//
// ⚠️ The limit of this arm, stated rather than faked: with a nil Lifecycle the
// enqueue never reads a task status at all, so this case cannot ALSO exhibit
// "a status that happens to name a state". The arm that proves an EXISTING
// status is not matched is TestEnqueue_PluginAnswerBeatsTaskStatus above.
// Wiring a Lifecycle with a nil PrerequisitePolicy to obtain a status here is
// not available: enqueue deliberately refuses that half-wired combination.
func TestEnqueue_NoDaemonOwner_WorkflowFileStartsAtInitial(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})
	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{Hydrator: &mockHydrator{}} // Lifecycle deliberately nil
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:        enqueuer,
		LocalEnqueuer:   enqueuer,
		DispatchDeps:    &dispatchDeps,
		ProcessResolver: newForeignVocabResolver(t),
		// No WorkflowStartStateResolver: this host genuinely cannot ask.
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "no-owner-1",
		"workflow": "simple-pipeline",
	})
	if result.IsError {
		t.Fatalf("a runtime with no daemon owner must not be refused; got: %s", daemonResultText(t, result))
	}
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected Workflow in enqueue request, got nil")
	}
	if enqueuer.lastReq.Workflow.StartState != "pending" {
		t.Errorf("StartState = %q, want the definition initial %q", enqueuer.lastReq.Workflow.StartState, "pending")
	}
}

func TestEnqueue_NoDaemonOwner_NothingResolvesRefuses(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})
	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{Hydrator: &mockHydrator{}} // Lifecycle deliberately nil
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:        enqueuer,
		LocalEnqueuer:   enqueuer,
		DispatchDeps:    &dispatchDeps,
		ProcessResolver: newForeignVocabResolver(t),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "no-owner-2",
	})
	if !result.IsError || !strings.Contains(daemonResultText(t, result), "dispatch_workflow_required") || enqueuer.lastReq.TaskID != "" {
		t.Fatalf("expected pre-enqueue workflow refusal: %s", daemonResultText(t, result))
	}
}
