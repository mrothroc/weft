package worker

import (
	"context"
	"slices"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const runWorkStageThreeGateProcessYAML = `
process:
  name: run-work-stage-characterization
  version: "1.0"
states:
  - name: work
    executor_action: implement
  - name: done
    terminal: true
    terminal_kind: success
initial: work
transitions:
  - from: work
    to: [done]
gate_bindings:
  - transition: {from: work, to: done}
    gate: gate_one
    auto: false
  - transition: {from: work, to: done}
    gate: gate_two
    auto: false
  - transition: {from: work, to: done}
    gate: gate_three
    auto: false
gates:
  gate_one:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
  gate_two:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
  gate_three:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
`

const runWorkStageSingleGateProcessYAML = `
process:
  name: run-work-stage-characterization
  version: "1.0"
states:
  - name: work
    executor_action: implement
  - name: done
    terminal: true
    terminal_kind: success
initial: work
transitions:
  - from: work
    to: [done]
gate_bindings:
  - transition: {from: work, to: done}
    gate: gate_one
    auto: false
gates:
  gate_one:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
`

func TestWorkflowRunner_GateEvaluationOrder(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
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
	lease := runWorkStageCharacterizationLease(runWorkStageThreeGateProcessYAML)

	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	gr.mu.Lock()
	got := append([]string(nil), gr.calls...)
	gr.mu.Unlock()

	want := []string{"gate_one", "gate_two", "gate_three"}
	if !slices.Equal(got, want) {
		t.Fatalf("gate invocation order = %v, want %v", got, want)
	}
}

func TestWorkflowRunner_GateShortCircuit(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "gate_two" {
			return rejectResult("gate_two", "gate two rejected"), nil
		}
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
	lease := runWorkStageCharacterizationLease(runWorkStageThreeGateProcessYAML)
	lease.Contract.RevisionBudget = 0

	if err := runner.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	gr.mu.Lock()
	got := append([]string(nil), gr.calls...)
	gr.mu.Unlock()

	want := []string{"gate_one", "gate_two"}
	if !slices.Equal(got, want) {
		t.Fatalf("gate invocations = %v, want %v", got, want)
	}
}

func TestWorkflowRunner_OmegaEscalation(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return rejectResult(gateNames[0], "gate rejected"), nil
		}
		return rejectResult("unknown", "gate rejected"), nil
	}}
	backend := &runWorkStageRecordingBackend{}
	prov := &wfMockProvisioner{}
	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: DefaultOmegaEscalationThreshold + 0.25, stable: true})
	lease := runWorkStageCharacterizationLease(runWorkStageSingleGateProcessYAML)

	if err := runner.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	failReasons := append([]string(nil), backend.failReasons...)
	escalateCalls := append([]wfEscalateCall(nil), backend.escalateCalls...)
	completeCalls := len(backend.completeCalls)
	backend.mu.Unlock()

	// WEAK_ENGINE escalation must NOT also call Fail: Fail is a terminal
	// status and calling it before Escalate leaves the task failed-and-
	// escalated (conflicting). The corrected path escalates only, matching
	// the budget/timeout escalation siblings.
	if len(failReasons) != 0 {
		t.Fatalf("Fail calls = %d, want 0 (WEAK_ENGINE escalates, does not fail)", len(failReasons))
	}
	if len(escalateCalls) != 1 {
		t.Fatalf("Escalate calls = %d, want 1", len(escalateCalls))
	}
	if escalateCalls[0].event.Reason != "WEAK_ENGINE" {
		t.Fatalf("Escalation reason = %q, want %q", escalateCalls[0].event.Reason, "WEAK_ENGINE")
	}
	if completeCalls != 0 {
		t.Fatalf("Complete calls = %d, want 0", completeCalls)
	}
}

// TestWorkflowRunner_SingleEscalationPerLease pins human precedence over omega
// and forbids another work attempt or report after mixed rejection.
func TestWorkflowRunner_SingleEscalationPerLease(t *testing.T) {
	attemptCount := 0
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		gn := "gate_one"
		if len(gateNames) > 0 {
			gn = gateNames[0]
		}
		attemptCount++
		if attemptCount == 1 {
			// Mixed rejection ends the lease before omega or another attempt.
			return &gate.RunResult{
				Accepted:       false,
				GateFamilyName: gn,
				Violations: []gate.Violation{
					{Type: "style", Description: "formatting", Severity: "low"},
					{Type: "architecture", Description: "choose cache backend", Severity: "high"},
				},
				Annotations: []any{"AUTO_FIX", "HUMAN_DECISION"},
				Results: []gate.GateResult{
					{Passed: false, GateName: gn},
				},
			}, nil
		}
		// Positive verdict control would complete if continuation were admitted.
		return approveResult(gn), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}
	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
	// Omega above threshold: the omega branch WOULD escalate (WEAK_ENGINE) if
	// the single-escalation short-circuit were not in place.
	runner.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: DefaultOmegaEscalationThreshold + 0.25, stable: true})
	lease := runWorkStageCharacterizationLease(runWorkStageSingleGateProcessYAML)
	lease.Contract.RevisionBudget = 3

	if err := runner.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	escalateCalls := append([]wfEscalateCall(nil), backend.escalateCalls...)
	backend.mu.Unlock()
	if eng.executeCalls != 1 || attemptCount != 1 || len(backend.completeCalls)+len(backend.failCalls) != 0 || prov.cleanedUp != 0 {
		t.Fatal("ordinary work after escalation")
	}

	if len(escalateCalls) != 1 {
		reasons := make([]string, 0, len(escalateCalls))
		for _, c := range escalateCalls {
			reasons = append(reasons, c.event.Reason)
		}
		t.Fatalf("expected exactly 1 escalation for the attempt, got %d (reasons: %v)", len(escalateCalls), reasons)
	}
	if escalateCalls[0].event.Reason != executor.EscalationReasonHumanReviewRequest {
		t.Fatalf("escalation reason = %q, want %q (human-decision must win over omega/WEAK_ENGINE)",
			escalateCalls[0].event.Reason, executor.EscalationReasonHumanReviewRequest)
	}
	// The initial execution did not spend a rejection-rerun credit.
	if escalateCalls[0].event.RevisionCount != 0 {
		t.Fatalf("escalation RevisionCount = %d, want 0 (no admitted reruns)",
			escalateCalls[0].event.RevisionCount)
	}
}

// TestWorkflowRunner_SingleEscalationPerLease_BudgetExhausted pins human
// precedence when the same attempted rejection exhausts the revision budget.
func TestWorkflowRunner_SingleEscalationPerLease_BudgetExhausted(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		gn := "gate_one"
		if len(gateNames) > 0 {
			gn = gateNames[0]
		}
		// Always return mixed violations: one auto-fixable, one human-decision.
		// With RevisionBudget=0 the first attempt is immediately over budget.
		return &gate.RunResult{
			Accepted:       false,
			GateFamilyName: gn,
			Violations: []gate.Violation{
				{Type: "style", Description: "formatting", Severity: "low"},
				{Type: "architecture", Description: "choose cache backend", Severity: "high"},
			},
			Annotations: []any{"AUTO_FIX", "HUMAN_DECISION"},
			Results: []gate.GateResult{
				{Passed: false, GateName: gn},
			},
		}, nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}
	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
	lease := runWorkStageCharacterizationLease(runWorkStageSingleGateProcessYAML)
	lease.Contract.RevisionBudget = 0 // attempt 0 is immediately over budget

	if err := runner.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	escalateCalls := append([]wfEscalateCall(nil), backend.escalateCalls...)
	completeCalls := len(backend.completeCalls)
	backend.mu.Unlock()

	if len(escalateCalls) != 1 {
		reasons := make([]string, 0, len(escalateCalls))
		for _, c := range escalateCalls {
			reasons = append(reasons, c.event.Reason)
		}
		t.Fatalf("expected exactly 1 escalation (human-decision only, no budget dup), got %d (reasons: %v)", len(escalateCalls), reasons)
	}
	if escalateCalls[0].event.Reason != executor.EscalationReasonHumanReviewRequest {
		t.Fatalf("escalation reason = %q, want %q", escalateCalls[0].event.Reason, executor.EscalationReasonHumanReviewRequest)
	}
	if completeCalls != 0 {
		t.Fatalf("Complete calls = %d, want 0 (attempt is terminal via escalation)", completeCalls)
	}
	if len(backend.failCalls) != 0 || eng.executeCalls != 1 || len(backend.auditRecords) != 1 || prov.cleanedUp != 0 {
		t.Fatal("ordinary work after escalation")
	}
}

// TestWorkflowRunner_RevisionCountIsRerunsUsed pins the used-credit display on
// the omega escalation path, independent of the one-based gate attempt.
func TestWorkflowRunner_RevisionCountIsRerunsUsed(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return rejectResult(gateNames[0], "gate rejected"), nil
		}
		return rejectResult("unknown", "gate rejected"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}
	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: DefaultOmegaEscalationThreshold + 0.25, stable: true})
	lease := runWorkStageCharacterizationLease(runWorkStageSingleGateProcessYAML)

	if err := runner.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	escalateCalls := append([]wfEscalateCall(nil), backend.escalateCalls...)
	backend.mu.Unlock()

	if len(escalateCalls) != 1 {
		t.Fatalf("expected exactly 1 escalation, got %d", len(escalateCalls))
	}
	if escalateCalls[0].event.Reason != "WEAK_ENGINE" {
		t.Fatalf("escalation reason = %q, want WEAK_ENGINE", escalateCalls[0].event.Reason)
	}
	// Escalation on the initial execution has no admitted reruns.
	if escalateCalls[0].event.RevisionCount != 0 {
		t.Fatalf("omega-path RevisionCount = %d, want 0 (no admitted reruns)", escalateCalls[0].event.RevisionCount)
	}
}

func TestWorkflowRunner_AnnotationPaddingAlignment(t *testing.T) {
	violations := []gate.Violation{
		{Type: "style", Description: "first finding", Severity: "low"},
		{Type: "test", Description: "second finding", Severity: "medium"},
	}
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) == 0 {
			return rejectResult("unknown", "gate rejected"), nil
		}
		return &gate.RunResult{
			Accepted:       false,
			GateFamilyName: gateNames[0],
			Violations:     violations,
			Annotations:    nil,
			Results: []gate.GateResult{
				{Passed: false, GateName: gateNames[0], Violations: violations},
			},
		}, nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}
	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}
	policy := &runWorkStageRecordingRetryPolicyProvider{delegate: NewFakeActionClassProvider()}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetRetryPolicyProvider(policy)
	lease := runWorkStageCharacterizationLease(runWorkStageSingleGateProcessYAML)
	lease.Contract.RevisionBudget = 0

	if err := runner.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	policy.mu.Lock()
	gotViolations := append([]gate.Violation(nil), policy.violations...)
	gotAnnotations := append([]any(nil), policy.annotations...)
	policy.mu.Unlock()

	if len(gotAnnotations) != len(gotViolations) {
		t.Fatalf("Partition annotations length = %d, want %d", len(gotAnnotations), len(gotViolations))
	}
	if len(gotViolations) != len(violations) {
		t.Fatalf("Partition violations length = %d, want %d", len(gotViolations), len(violations))
	}
	for i, annotation := range gotAnnotations {
		if annotation != nil {
			t.Fatalf("Partition annotation %d = %#v, want nil", i, annotation)
		}
	}
}

func runWorkStageCharacterizationLease(processYAML string) executor.TaskLease {
	lease := newTestLease("run-work-stage-characterization", "work", "done")
	lease.Workflow.ProcessYAML = processYAML
	return lease
}

type runWorkStageRecordingBackend struct {
	wfMockBackend
	failReasons []string
}

func (m *runWorkStageRecordingBackend) Fail(_ context.Context, leaseToken string, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failCalls = append(m.failCalls, leaseToken)
	m.failReasons = append(m.failReasons, reason)
	return nil
}

type runWorkStageOmegaQuerier struct {
	omega  float64
	stable bool
}

func (q runWorkStageOmegaQuerier) GetEngineOmegaAtGate(context.Context, string, string) (float64, bool) {
	return q.omega, q.stable
}

type runWorkStageRecordingRetryPolicyProvider struct {
	mu          sync.Mutex
	delegate    RetryPolicyProvider
	gateName    string
	violations  []gate.Violation
	annotations []any
}

func (p *runWorkStageRecordingRetryPolicyProvider) Partition(gateName string, violations []gate.Violation, annotations []any) ([]gate.Violation, []any, []gate.Violation, []any) {
	p.mu.Lock()
	p.gateName = gateName
	p.violations = append([]gate.Violation(nil), violations...)
	p.annotations = append([]any(nil), annotations...)
	p.mu.Unlock()
	return p.delegate.Partition(gateName, violations, annotations)
}

func (p *runWorkStageRecordingRetryPolicyProvider) EscalationPrompt(gateName string, violations []gate.Violation, annotations []any, fallback string) (string, []string) {
	return p.delegate.EscalationPrompt(gateName, violations, annotations, fallback)
}

func (p *runWorkStageRecordingRetryPolicyProvider) ShouldEscalate(violations []gate.Violation, annotations []any) bool {
	return p.delegate.ShouldEscalate(violations, annotations)
}

func (p *runWorkStageRecordingRetryPolicyProvider) ClassifyForRetry(violations []gate.Violation, annotations []any) []string {
	return p.delegate.ClassifyForRetry(violations, annotations)
}
