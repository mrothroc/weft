package worker

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// reviewFixDecideProcessYAML defines a minimal process for testing the
// review-fix-decide workflow. The engine runs at the state that declares an
// executor action, then the code_review gate evaluates the transition to the
// terminal state.
//
// When a future change adds a dedicated "reviewing" state, this
// YAML can be updated to use reviewing as the work state instead.
const reviewFixDecideProcessYAML = `
process:
  name: review-fix-decide-test
  version: "1.0"
  description: "Test process for review-fix-decide E2E scenarios"

states:
  - name: todo
  - name: in_progress
    executor_action: implement
  - name: completed
    terminal: true
    terminal_kind: success

initial: todo

transitions:
  - from: todo
    to: [in_progress]
  - from: in_progress
    to: [completed]

gate_bindings:
  - transition: {from: in_progress, to: completed}
    gate: code_review
    auto: false
`

// newReviewFixDecideLease creates a TaskLease for the review-fix-decide tests.
func newReviewFixDecideLease(budget int) executor.TaskLease {
	return executor.TaskLease{Run: fixtureRun("rfd-lease-token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute,
		LeaseToken:     "rfd-lease-token",
		TaskID:         "rfd-task-001",
		TaskSpec:       json.RawMessage(`{"title":"review-fix-decide test task"}`),
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			RevisionBudget: budget,
			GateNames:      []string{"code_review"},
		},
		Workflow: &executor.WorkflowSpec{
			ProcessYAML: reviewFixDecideProcessYAML,
			StartState:  "todo",
			TargetState: "completed",
		},
	}
}

// --- Scenario 1: AUTO_FIX loop ---
// Gate rejects on first attempt with violations (simulating AUTO_FIX findings).
// Engine revises. Gate approves on retry. Workflow completes.

func TestReviewFixDecide_AutoFixLoop(t *testing.T) {
	var mu sync.Mutex
	codeReviewAttempt := 0

	eng := &wfMockEngine{output: gate.StageOutput{Stage: "impl", Data: "implementation code"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(gateNames) > 0 && gateNames[0] == "code_review" {
			codeReviewAttempt++
			if codeReviewAttempt == 1 {
				// First attempt: reject with AUTO_FIX-class violations.
				return &gate.RunResult{
					Accepted:       false,
					GateFamilyName: "code_review",
					Violations: []gate.Violation{
						{Type: "security", Description: "SQL injection vulnerability in query builder", Severity: "high"},
						{Type: "testing", Description: "Missing unit test for error path", Severity: "medium"},
					},
					Results: []gate.GateResult{
						{Passed: false, GateName: "code_review", Violations: []gate.Violation{
							{Type: "security", Description: "SQL injection vulnerability in query builder", Severity: "high"},
							{Type: "testing", Description: "Missing unit test for error path", Severity: "medium"},
						}},
					},
				}, nil
			}
			// Second attempt: approve (engine fixed the issues).
			return approveResult("code_review"), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newReviewFixDecideLease(3)

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	// Verify engine was called: 1 initial execute + 1 revision.
	eng.mu.Lock()
	execCalls := eng.executeCalls
	lastSpec := eng.lastTaskSpec
	eng.mu.Unlock()

	if execCalls != 2 {
		t.Errorf("expected 2 execute calls (initial + retry), got %d", execCalls)
	}

	// Verify revised TaskSpec carries the findings from the rejected attempt.
	if lastSpec == nil {
		t.Fatal("expected revised task spec to be captured")
	}
	var spec map[string]any
	if err := json.Unmarshal(lastSpec, &spec); err == nil {
		revision, ok := spec["revision"].(map[string]any)
		if !ok {
			t.Fatal("expected revision object in task spec")
		}
		if attempt, ok := revision["attempt"].(float64); !ok || int(attempt) != 1 {
			t.Fatalf("expected revision attempt=1, got %#v", revision["attempt"])
		}
		findings, ok := revision["findings"].([]any)
		if !ok || len(findings) != 2 {
			t.Fatalf("expected 2 findings in task spec revision, got %#v", revision["findings"])
		}
		first, _ := findings[0].(map[string]any)
		if first["message"] != "SQL injection vulnerability in query builder" {
			t.Errorf("unexpected first finding: %#v", first["message"])
		}
	} else if !strings.Contains(string(lastSpec), "REVISION") || !strings.Contains(string(lastSpec), "SQL injection vulnerability in query builder") {
		t.Fatal("expected revision context (JSON or text preamble) in task spec")
	}

	// Verify workflow completed (no escalation).
	backend.mu.Lock()
	completeCount := len(backend.completeCalls)
	escalateCount := len(backend.escalateCalls)
	failCount := len(backend.failCalls)
	backend.mu.Unlock()

	if completeCount == 0 {
		t.Error("expected backend.Complete to be called")
	}
	if escalateCount != 0 {
		t.Errorf("expected no escalation calls, got %d", escalateCount)
	}
	if failCount != 0 {
		t.Errorf("expected no fail calls, got %d", failCount)
	}

	// Verify the gate was called exactly twice.
	mu.Lock()
	finalAttempt := codeReviewAttempt
	mu.Unlock()
	if finalAttempt != 2 {
		t.Errorf("expected code_review gate called 2 times, got %d", finalAttempt)
	}
}

// --- Scenario 2: HUMAN_DECISION escalation + resume ---
// Part A: Gate always rejects → budget exhausted → Escalate + Fail.
// Part B: Resume with ResumeDecisions → gate approves → completed.

func TestReviewFixDecide_EscalationAndResume(t *testing.T) {
	// --- Part A: Escalation due to persistent findings ---
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "impl", Data: "implementation code"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			// Always reject with HUMAN_DECISION-class violations.
			return &gate.RunResult{
				Accepted:       false,
				GateFamilyName: gateNames[0],
				Violations: []gate.Violation{
					{Type: "architecture", Description: "Ambiguous API contract: REST vs gRPC not decided", Severity: "high"},
				},
				Results: []gate.GateResult{
					{Passed: false, GateName: gateNames[0], Violations: []gate.Violation{
						{Type: "architecture", Description: "Ambiguous API contract: REST vs gRPC not decided", Severity: "high"},
					}},
				},
			}, nil
		}
		return rejectResult("unknown", "always fails"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newReviewFixDecideLease(2) // budget of 2 → exhausted after 2 rejections

	err := runner.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("Part A: RunWorkflow returned error: %v", err)
	}

	// Verify escalation was triggered.
	backend.mu.Lock()
	escalateCount := len(backend.escalateCalls)
	failCount := len(backend.failCalls)
	var escalationEvent executor.EscalationEvent
	if escalateCount > 0 {
		escalationEvent = backend.escalateCalls[escalateCount-1].event
	}
	backend.mu.Unlock()

	if escalateCount == 0 {
		t.Fatal("Part A: expected at least one escalation call after budget exhaustion")
	}
	if failCount != 0 {
		t.Fatalf("Part A: expected no fail calls after budget exhaustion, got %d", failCount)
	}
	if escalationEvent.Reason != "BUDGET_EXHAUSTED" {
		t.Fatalf("Part A: expected BUDGET_EXHAUSTED reason, got %q", escalationEvent.Reason)
	}
	if escalationEvent.TaskID != "rfd-task-001" {
		t.Fatalf("Part A: expected task ID rfd-task-001, got %q", escalationEvent.TaskID)
	}

	// Verify engine was called: 1 execute + budget revision calls.
	eng.mu.Lock()
	partAExec := eng.executeCalls
	partASpec := eng.lastTaskSpec
	eng.mu.Unlock()

	if partAExec != 3 {
		t.Errorf("Part A: expected 3 execute calls (initial + 2 retries), got %d", partAExec)
	}
	if partASpec == nil {
		t.Fatal("Part A: expected revised task spec to be captured")
	}
	partASpecStr := string(partASpec)
	if !strings.Contains(partASpecStr, "\"revision\"") && !strings.Contains(partASpecStr, "REVISION") {
		t.Fatal("Part A: expected revision context in task spec after retries")
	}

	// --- Part B: Resume with human decision context ---
	// Simulate: human resolved the escalation with "Use gRPC for internal services".
	// Build a resume lease that starts from the beginning with decision context.
	captureEngine := &specCaptureEngine{
		output: gate.StageOutput{Stage: "impl", Data: "fixed implementation"},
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
	resumeLease := newReviewFixDecideLease(3)
	resumeLease.LeaseToken = "rfd-resume-token"
	resumeLease.ResumeDecisions = []executor.ResumeDecision{
		{
			ID:           "escalation-rfd-001",
			Question:     "Ambiguous API contract: REST vs gRPC not decided",
			Answer:       "Use gRPC for internal services, REST for external APIs",
			DecisionType: "escalation_answer",
		},
	}

	err = runner2.RunWorkflow(context.Background(), &resumeLease)
	if err != nil {
		t.Fatalf("Part B: RunWorkflow returned error: %v", err)
	}

	// Verify workflow completed after resume.
	backend2.mu.Lock()
	partBComplete := len(backend2.completeCalls)
	partBEscalate := len(backend2.escalateCalls)
	backend2.mu.Unlock()

	if partBComplete == 0 {
		t.Error("Part B: expected workflow to complete after resume")
	}
	if partBEscalate != 0 {
		t.Errorf("Part B: expected no escalation on resumed workflow, got %d", partBEscalate)
	}

	// Verify engine received the decision context.
	captureEngine.mu.Lock()
	specStr := string(captureEngine.lastSpec)
	captureEngine.mu.Unlock()

	// Decisions are injected as structured JSON (resume_decisions key) when the
	// spec is JSON, or under the markdown header when it is not — the
	// question/answer assertions below prove the engine received the context
	// either way.
	if !strings.Contains(specStr, "Ambiguous API contract: REST vs gRPC not decided") {
		t.Error("Part B: expected task spec to contain the escalation question")
	}
	if !strings.Contains(specStr, "Use gRPC for internal services") {
		t.Error("Part B: expected task spec to contain the human's answer")
	}
}

// --- Scenario 3: KB auto-resolve (HUMAN_DECISION with KB match) ---
// Gate rejects on attempt 1 with decision-point violations. On attempt 2,
// the engine has applied the KB resolution (simulated by the revision context
// carrying the findings), and the gate approves. No escalation needed.

func TestReviewFixDecide_KBAutoResolve(t *testing.T) {
	var mu sync.Mutex
	codeReviewAttempt := 0

	// Use a custom engine that captures revision context details.
	kbEngine := &kbCaptureEngine{
		output: gate.StageOutput{Stage: "impl", Data: "kb-resolved implementation"},
	}

	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(gateNames) > 0 && gateNames[0] == "code_review" {
			codeReviewAttempt++
			if codeReviewAttempt == 1 {
				// First attempt: reject with violations that describe a decision
				// point. In the real flow, GateService would classify these as
				// HUMAN_DECISION, find a KB match, reclassify as AUTO_FIX, and
				// append the KB resolution to the recommendation.
				return &gate.RunResult{
					Accepted:       false,
					GateFamilyName: "code_review",
					Violations: []gate.Violation{
						{
							Type:        "architecture",
							Description: "Authentication strategy not specified: session-based vs JWT tokens",
							Severity:    "high",
						},
					},
					Results: []gate.GateResult{
						{Passed: false, GateName: "code_review", Violations: []gate.Violation{
							{
								Type:        "architecture",
								Description: "Authentication strategy not specified: session-based vs JWT tokens",
								Severity:    "high",
							},
						}},
					},
				}, nil
			}
			// Second attempt: approve. The engine applied the KB resolution
			// (e.g., "Use JWT" from a prior KB decision) and the code now passes.
			return approveResult("code_review"), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return kbEngine, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newReviewFixDecideLease(3)

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	// Verify engine was called with revision context containing the KB-relevant violations.
	kbEngine.mu.Lock()
	execCalls := kbEngine.executeCalls
	lastSpec := kbEngine.lastTaskSpec
	kbEngine.mu.Unlock()

	if execCalls != 2 {
		t.Errorf("expected 2 execute calls (initial + retry), got %d", execCalls)
	}

	// Verify revised TaskSpec carries the decision-point violation.
	if lastSpec == nil {
		t.Fatal("expected revised task spec to be captured")
	}
	var spec map[string]any
	if err := json.Unmarshal(lastSpec, &spec); err == nil {
		revision, ok := spec["revision"].(map[string]any)
		if !ok {
			t.Fatal("expected revision object in task spec")
		}
		findings, ok := revision["findings"].([]any)
		if !ok || len(findings) != 1 {
			t.Fatalf("expected 1 finding in task spec revision, got %#v", revision["findings"])
		}
		finding, _ := findings[0].(map[string]any)
		if finding["message"] != "Authentication strategy not specified: session-based vs JWT tokens" {
			t.Errorf("unexpected finding description: %#v", finding["message"])
		}
	} else if !strings.Contains(string(lastSpec), "REVISION") || !strings.Contains(string(lastSpec), "Authentication strategy not specified: session-based vs JWT tokens") {
		t.Fatal("expected revision context (JSON or text preamble) in task spec")
	}

	// Verify workflow completed without escalation.
	backend.mu.Lock()
	completeCount := len(backend.completeCalls)
	escalateCount := len(backend.escalateCalls)
	failCount := len(backend.failCalls)
	backend.mu.Unlock()

	if completeCount == 0 {
		t.Error("expected backend.Complete to be called")
	}
	if escalateCount != 0 {
		t.Errorf("expected no escalation (KB auto-resolved), got %d", escalateCount)
	}
	if failCount != 0 {
		t.Errorf("expected no fail calls, got %d", failCount)
	}

	// Verify gate was called exactly twice (reject then approve).
	mu.Lock()
	finalAttempt := codeReviewAttempt
	mu.Unlock()
	if finalAttempt != 2 {
		t.Errorf("expected code_review gate called 2 times, got %d", finalAttempt)
	}
}

// --- kbCaptureEngine ---
// Like wfMockEngine but with explicit capture of the retried TaskSpec for KB tests.

type kbCaptureEngine struct {
	mu           sync.Mutex
	executeCalls int
	output       gate.StageOutput
	lastTaskSpec json.RawMessage
}

func (e *kbCaptureEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.executeCalls++
	e.lastTaskSpec = make(json.RawMessage, len(lease.TaskSpec))
	copy(e.lastTaskSpec, lease.TaskSpec)
	return e.output, nil
}
