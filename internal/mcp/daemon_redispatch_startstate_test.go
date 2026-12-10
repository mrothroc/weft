package mcp_test

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

// This file is the AC1 evidence for the REDISPATCH path. Before the cutover
// buildRedispatchWorkflowSpec did:
//
//	workflowState := esc.Metadata["workflow_state"]
//	if workflowState == "" { workflowState = task.Status }
//	if workflowState != "" { wfSpec.StartState = workflowState }
//
// — an UNCONDITIONAL override that never consulted def.States, so a foreign
// status reached the worker's fail-closed refusal. ADR 0015 moves both the
// precedence rule and the membership question into the plugin: the host sends
// BOTH carriers and writes back whatever comes home.

// escalatedLifecycle is a DispatchLifecycle whose task status and escalated
// state are both settable, so a redispatch test can carry a NON-EMPTY status
// (loadRedispatchContext requires task.Status == EscalatedState()).
type escalatedLifecycle struct {
	mockLifecycle
	escalated string
}

func (e *escalatedLifecycle) EscalatedState() string { return e.escalated }

func redispatchStartStateTool(t *testing.T, enqueuer *mockEnqueuer, status string, meta map[string]string, resolver mcp.WorkflowStartStateResolver) *mcp.DaemonTool {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"simple-pipeline": processfixture.SimplePipelineProcessYAML,
	})
	procResolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	lifecycle := &escalatedLifecycle{
		mockLifecycle: mockLifecycle{processName: "simple-pipeline", status: status},
		escalated:     status,
	}
	deps := mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: lifecycle}
	escProvider := &workflowEscalationProvider{escalation: &escalation.Escalation{
		ID: "resume-escalation", TaskID: "resume-task", ExecutorName: "test-exec",
		Metadata: meta,
	}}
	return newReceiptDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer: enqueuer, LocalEnqueuer: enqueuer, DispatchDeps: &deps,
		ConsumerLiveness: LiveTestConsumer(),
		ProjectRoot:      LiveTestProjectRoot(t),
		ProcessResolver:  procResolver, EscalationProvider: escProvider,
		WorkflowStartStateResolver: resolver,
	})
}

// TestRedispatch_RecordedStateIsForwardedNotApplied: the plugin's answer is
// deliberately NEITHER the recorded workflow_state NOR the task status, so the
// test fails if the host re-applies its own precedence rule to either carrier.
func TestRedispatch_RecordedStateIsForwardedNotApplied(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "done",
		Source:      daemonproto.WorkflowStartSourceRecordedState,
		ProcessName: "simple-pipeline",
	}}
	tool := redispatchStartStateTool(t, enqueuer, "processing",
		map[string]string{"workflow_state": "pending"}, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}

	if fake.calls != 1 {
		t.Fatalf("resolver calls = %d, want 1", fake.calls)
	}
	if fake.lastReq.RecordedState == nil {
		t.Fatal("RecordedState was nil; the escalation recorded a workflow_state and the host must forward it")
	}
	if *fake.lastReq.RecordedState != "pending" {
		t.Errorf("forwarded RecordedState = %q, want %q", *fake.lastReq.RecordedState, "pending")
	}
	if fake.lastReq.Status == nil || *fake.lastReq.Status != "processing" {
		t.Errorf("forwarded Status = %v, want %q: the host sends BOTH carriers and lets the plugin rank them", fake.lastReq.Status, "processing")
	}

	wf := enqueuer.lastReq.Workflow
	if wf == nil {
		t.Fatal("expected Workflow in redispatch request, got nil")
	}
	switch wf.StartState {
	case "pending":
		t.Fatal(`StartState = "pending": the host applied the recorded workflow_state itself. ADR 0015 moved that precedence rule into the plugin`)
	case "processing":
		t.Fatal(`StartState = "processing": the host fell back to task.Status itself, which is the unconditional override ADR 0015 deleted`)
	case "done":
		// The plugin's answer, which is what must land on the lease.
	default:
		t.Fatalf("StartState = %q, want the plugin's answer %q", wf.StartState, "done")
	}
}

// TestRedispatch_AbsentMetadataSendsNilRecordedState: absent and
// present-but-empty must stay distinguishable on this protocol, so the host
// reads the metadata map with the two-value form.
func TestRedispatch_AbsentMetadataSendsNilRecordedState(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "pending",
		Source:      daemonproto.WorkflowStartSourceInitial,
		ProcessName: "simple-pipeline",
	}}
	tool := redispatchStartStateTool(t, enqueuer, "processing", map[string]string{}, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}
	if fake.lastReq.RecordedState != nil {
		t.Errorf("RecordedState = %q, want nil: no workflow_state key was recorded", *fake.lastReq.RecordedState)
	}
}

// TestRedispatch_EmptyMetadataValueIsNotAbsent is the near-miss control for the
// case above: a RECORDED but empty workflow_state must arrive as a non-nil
// pointer to "". Without this arm the two-value map read and a plain read are
// indistinguishable.
func TestRedispatch_EmptyMetadataValueIsNotAbsent(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "pending",
		Source:      daemonproto.WorkflowStartSourceInitial,
		ProcessName: "simple-pipeline",
	}}
	tool := redispatchStartStateTool(t, enqueuer, "processing",
		map[string]string{"workflow_state": ""}, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}
	if fake.lastReq.RecordedState == nil {
		t.Fatal("RecordedState was nil for a RECORDED empty workflow_state; absent and present-but-empty must stay distinguishable")
	}
	if *fake.lastReq.RecordedState != "" {
		t.Errorf("RecordedState = %q, want the empty string that was recorded", *fake.lastReq.RecordedState)
	}
}

// TestRedispatch_ForeignStatusNoLongerWrittenOntoLease: the deleted code
// assigned task.Status unconditionally, so a status naming no state in the
// definition landed on the lease and the worker's fail-closed check refused the
// run. The plugin now answers the definition initial instead.
func TestRedispatch_ForeignStatusNoLongerWrittenOntoLease(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "pending",
		Source:      daemonproto.WorkflowStartSourceInitial,
		ProcessName: "simple-pipeline",
	}}
	const foreign = "awaiting_human_decision" // names no state in simple-pipeline
	tool := redispatchStartStateTool(t, enqueuer, foreign, map[string]string{}, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}
	wf := enqueuer.lastReq.Workflow
	if wf == nil {
		t.Fatal("expected Workflow in redispatch request, got nil")
	}
	if wf.StartState == foreign {
		t.Fatalf("StartState = %q: a status naming no state was written onto the lease, which is the unconditional override ADR 0015 deleted; the worker would refuse this run", foreign)
	}
	if wf.StartState != "pending" {
		t.Errorf("StartState = %q, want the plugin's answer %q", wf.StartState, "pending")
	}
}
