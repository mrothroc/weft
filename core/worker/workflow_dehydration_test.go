package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
)

func TestWorkflowRunner_PropagatesPluginCrashFromGate(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return nil, fmt.Errorf("writing to plugin stdin: %w", syscall.EPIPE)
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err == nil {
		t.Fatal("expected plugin crash error")
	}
	if !coreplugin.IsPluginCrash(err) {
		t.Fatalf("expected plugin crash classification, got %v", err)
	}

	backend.mu.Lock()
	failCount := len(backend.failCalls)
	completeCount := len(backend.completeCalls)
	backend.mu.Unlock()
	if failCount != 0 {
		t.Fatalf("workflow runner should propagate plugin crash without failing backend directly, got %d fail calls", failCount)
	}
	if completeCount != 0 {
		t.Fatalf("workflow runner should not complete after plugin crash, got %d complete calls", completeCount)
	}
}

// --- mock dehydrator ---

type mockDehydrator struct {
	payload *executor.DehydrationPayload
	err     error
	called  bool
}

func (m *mockDehydrator) Dehydrate(_ context.Context, _ *executor.Workspace, state executor.DehydrationContext) (*executor.DehydrationPayload, error) {
	m.called = true
	if m.err != nil {
		return nil, m.err
	}
	if m.payload != nil {
		return m.payload, nil
	}
	return &executor.DehydrationPayload{
		WorkspacePatch: []byte("mock patch data"),
		PatchFormat:    executor.PatchFormatGitDiffUnified,
		ProcessState:   state.ProcessState,
		Model:          state.Model,
		RevisionCount:  state.RevisionCount,
		GateHistory:    state.GateHistory,
		ImageDigest:    state.ImageDigest,
	}, nil
}

func TestWorkflowRunner_DehydrationOnWaitingForHuman(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "verify", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}
	dehydrator := &mockDehydrator{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetDehydrator(dehydrator)

	// Start from verified, targeting waiting_for_human — this causes verified
	// to transition to waiting_for_human (preferred target), triggering dehydration.
	lease := newTestLease("software-engineering", "verified", "waiting_for_human")

	err := runner.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	if !dehydrator.called {
		t.Fatal("expected dehydrator to be called on escalated state")
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	if len(backend.escalateCalls) == 0 {
		t.Fatal("expected at least one escalation call")
	}

	evt := backend.escalateCalls[len(backend.escalateCalls)-1].event
	if evt.Reason != "WAITING_FOR_HUMAN" {
		t.Fatalf("expected WAITING_FOR_HUMAN reason, got %q", evt.Reason)
	}
	if evt.Dehydration == nil {
		t.Fatal("expected non-nil dehydration payload on escalation event")
	}
	if string(evt.Dehydration.WorkspacePatch) != "mock patch data" {
		t.Errorf("workspace patch: got %q, want %q", evt.Dehydration.WorkspacePatch, "mock patch data")
	}
	if evt.Dehydration.ProcessState != "waiting_for_human" {
		t.Errorf("process state: got %q, want %q", evt.Dehydration.ProcessState, "waiting_for_human")
	}
}

func TestWorkflowRunner_UsesProcessDefinedEscalationHandler(t *testing.T) {
	const customEscalationProcessYAML = `
process:
  name: escalation-handler-test
  version: "1.0"
  description: "Test process for process-defined escalation handlers"

states:
  - name: todo
  - name: awaiting_operator
    escalation_handler: operator_input
  - name: completed
    terminal: true
    terminal_kind: success

initial: todo

transitions:
  - from: todo
    to: [awaiting_operator]
  - from: awaiting_operator
    to: [completed]

gate_bindings: []
preconditions: []
gates: {}

hints:
  escalation_handler.operator_input: >
    Operator input required for task {task_id} in {worktree_path}.

params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`

	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &wfMockEngine{}, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, &wfMockGateRunner{
		fn: func(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
			return approveResult("unused"), nil
		},
	})

	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
		LeaseToken:     "lease-custom-escalation",
		TaskID:         "task-custom-escalation",
		TaskSpec:       json.RawMessage(`{"title":"custom escalation"}`),
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			WorkspaceMode: "ephemeral",
		},
		Workflow: &executor.WorkflowSpec{
			ProcessYAML: customEscalationProcessYAML,
			StartState:  "todo",
			TargetState: "completed",
		},
	}

	if err := runner.RunWorkflow(context.Background(), lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalation call, got %d", len(backend.escalateCalls))
	}

	evt := backend.escalateCalls[0].event
	if evt.Reason != "OPERATOR_INPUT" {
		t.Fatalf("expected OPERATOR_INPUT reason, got %q", evt.Reason)
	}
	if !strings.Contains(evt.Question, "task-custom-escalation") {
		t.Fatalf("expected interpolated task_id in question, got %q", evt.Question)
	}
	if evt.Metadata["workflow_state"] != "awaiting_operator" {
		t.Fatalf("expected workflow_state awaiting_operator, got %q", evt.Metadata["workflow_state"])
	}
}

func TestWorkflowRunner_NoDehydratorPreservesExistingBehavior(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "verify", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	// Deliberately do NOT call SetDehydrator.

	lease := newTestLease("software-engineering", "verified", "waiting_for_human")

	err := runner.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	if len(backend.escalateCalls) == 0 {
		t.Fatal("expected at least one escalation call")
	}

	evt := backend.escalateCalls[len(backend.escalateCalls)-1].event
	if evt.Dehydration != nil {
		t.Errorf("expected nil dehydration when no dehydrator set, got %+v", evt.Dehydration)
	}
}

func TestWorkflowRunner_DehydrationErrorPropagates(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "verify", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}
	dehydrator := &mockDehydrator{err: errors.New("git diff failed: permission denied")}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetDehydrator(dehydrator)

	lease := newTestLease("software-engineering", "verified", "waiting_for_human")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err == nil {
		t.Fatal("expected error when dehydration fails")
	}
	if !strings.Contains(err.Error(), "git diff failed") {
		t.Errorf("error does not contain dehydration failure: %v", err)
	}

	if !dehydrator.called {
		t.Fatal("expected dehydrator to be called")
	}

	// Verify Escalate was NOT called when dehydration fails.
	backend.mu.Lock()
	defer backend.mu.Unlock()

	// Check that no escalation with ESCALATED reason was made.
	for _, esc := range backend.escalateCalls {
		if esc.event.Reason == "ESCALATED" {
			t.Error("expected Escalate NOT to be called when dehydration fails")
		}
	}
}

// --- resume / rehydration tests ---

// specCaptureEngine wraps an engine and captures the task spec from each Execute call.
type specCaptureEngine struct {
	mu       sync.Mutex
	lastSpec json.RawMessage
	output   gate.StageOutput
}

func (e *specCaptureEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	e.lastSpec = make(json.RawMessage, len(lease.TaskSpec))
	copy(e.lastSpec, lease.TaskSpec)
	e.mu.Unlock()
	return e.output, nil
}

// TestWorkflowRunner_ResumeFromWaitingForHuman verifies that starting a workflow
// from waiting_for_human state (as a cloud worker does after rehydration) transitions
// to in_progress, runs the engine with decision context, and completes successfully.
func TestWorkflowRunner_ResumeFromWaitingForHuman(t *testing.T) {
	captureEngine := &specCaptureEngine{
		output: gate.StageOutput{Stage: "impl", Data: "output"},
	}

	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return captureEngine, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)

	// Build a resume lease: starting from waiting_for_human with a decision context.
	lease := newTestLease("software-engineering", "waiting_for_human", "completed")
	lease.ResumeDecisions = []executor.ResumeDecision{
		{
			ID:           "escalation-001",
			Question:     "Should we use REST or gRPC?",
			Answer:       "Use gRPC for internal services",
			DecisionType: "escalation_answer",
		},
	}

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	// Verify workflow completed.
	backend.mu.Lock()
	completeCount := len(backend.completeCalls)
	escalateCount := len(backend.escalateCalls)
	backend.mu.Unlock()

	if completeCount == 0 {
		t.Error("expected workflow to complete after resume from waiting_for_human")
	}
	if escalateCount != 0 {
		t.Errorf("expected no escalation, got %d", escalateCount)
	}

	// Verify the engine received the decision context in the task spec.
	captureEngine.mu.Lock()
	specStr := string(captureEngine.lastSpec)
	captureEngine.mu.Unlock()

	// Decisions are injected as structured JSON (resume_decisions key) when the
	// spec is JSON, or under the markdown header when it is not — the
	// question/answer assertions below prove the engine received the context
	// either way.
	if !strings.Contains(specStr, "Should we use REST or gRPC?") {
		t.Error("expected task spec to contain the escalation question")
	}
	if !strings.Contains(specStr, "Use gRPC for internal services") {
		t.Error("expected task spec to contain the escalation answer")
	}
}

// TestWorkflowRunner_ResumeFromWaitingForHuman_NoResumeDecisions verifies that
// resuming from waiting_for_human without a decision context still works.
func TestWorkflowRunner_ResumeFromWaitingForHuman_NoResumeDecisions(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "impl", Data: "output"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "waiting_for_human", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.completeCalls) == 0 {
		t.Error("expected workflow to complete after resume from waiting_for_human")
	}
}

// TestWorkflowRunner_DehydrateRehydrateComplete is an E2E test that simulates
// the full cloud worker resume cycle:
// Phase 1: Run workflow until it hits waiting_for_human (dehydrate).
// Phase 2: Build a resume lease with decision context, run to completion (rehydrate).
func TestWorkflowRunner_DehydrateRehydrateComplete(t *testing.T) {
	// Phase 1: Run to waiting_for_human.
	eng1 := &wfMockEngine{output: gate.StageOutput{Stage: "verify", Data: "artifact"}}
	gr1 := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend1 := &wfMockBackend{}
	prov1 := &wfMockProvisioner{}

	factory1 := func(_ string) (executor.RuntimeEngine, error) {
		return eng1, nil
	}

	runner1 := NewWorkflowRunner(backend1, factory1, prov1, gr1)
	// Start from verified targeting waiting_for_human. The workflow transitions
	// verified -> waiting_for_human, escalates, and returns.
	lease1 := newTestLease("software-engineering", "verified", "waiting_for_human")

	err := runner1.RunWorkflow(context.Background(), &lease1)
	if !isHandledOutcome(err) {
		t.Fatalf("Phase 1: RunWorkflow returned error: %v", err)
	}

	// Verify phase 1: escalation was raised.
	backend1.mu.Lock()
	if len(backend1.escalateCalls) == 0 {
		backend1.mu.Unlock()
		t.Fatal("Phase 1: expected at least one escalation call")
	}
	evt := backend1.escalateCalls[len(backend1.escalateCalls)-1].event
	if evt.Reason != "WAITING_FOR_HUMAN" {
		backend1.mu.Unlock()
		t.Fatalf("Phase 1: expected WAITING_FOR_HUMAN, got %q", evt.Reason)
	}
	backend1.mu.Unlock()

	// Phase 2: Resume from waiting_for_human with KB decision.
	captureEngine := &specCaptureEngine{
		output: gate.StageOutput{Stage: "impl", Data: "completed work"},
	}
	gr2 := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend2 := &wfMockBackend{}
	prov2 := &wfMockProvisioner{}

	factory2 := func(_ string) (executor.RuntimeEngine, error) {
		return captureEngine, nil
	}

	runner2 := NewWorkflowRunner(backend2, factory2, prov2, gr2)

	lease2 := newTestLease("software-engineering", "waiting_for_human", "completed")
	lease2.ResumeDecisions = []executor.ResumeDecision{
		{
			ID:           "esc-resolved-001",
			Question:     "How should we handle the edge case?",
			Answer:       "Return an error and let the caller retry",
			DecisionType: "escalation_answer",
		},
	}

	err = runner2.RunWorkflow(context.Background(), &lease2)
	if err != nil {
		t.Fatalf("Phase 2: RunWorkflow returned error: %v", err)
	}

	// Verify phase 2: completed successfully.
	backend2.mu.Lock()
	defer backend2.mu.Unlock()
	if len(backend2.completeCalls) == 0 {
		t.Fatal("Phase 2: expected workflow to complete")
	}
	if len(backend2.escalateCalls) != 0 {
		t.Fatalf("Phase 2: expected no escalation, got %d", len(backend2.escalateCalls))
	}

	// Verify engine received the decision context.
	captureEngine.mu.Lock()
	specStr := string(captureEngine.lastSpec)
	captureEngine.mu.Unlock()

	if !strings.Contains(specStr, "How should we handle the edge case?") {
		t.Error("Phase 2: engine did not receive escalation question")
	}
	if !strings.Contains(specStr, "Return an error and let the caller retry") {
		t.Error("Phase 2: engine did not receive escalation answer")
	}
}
