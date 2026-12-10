package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/testutil/fixture"
)

// --- workflow-specific mock types ---

type wfMockEngine struct {
	mu           sync.Mutex
	executeCalls int
	output       gate.StageOutput
	err          error
	lastTaskSpec json.RawMessage
	taskSpecs    []json.RawMessage
}

func (m *wfMockEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.executeCalls++
	m.lastTaskSpec = lease.TaskSpec
	specCopy := make(json.RawMessage, len(lease.TaskSpec))
	copy(specCopy, lease.TaskSpec)
	m.taskSpecs = append(m.taskSpecs, specCopy)
	return m.output, m.err
}

type wfMockGateRunner struct {
	mu    sync.Mutex
	calls []string
	fn    func(ctx context.Context, gateNames []string, output gate.StageOutput) (*gate.RunResult, error)
}

func (m *wfMockGateRunner) RunGates(ctx context.Context, gateNames []string, output gate.StageOutput) (*gate.RunResult, error) {
	m.mu.Lock()
	m.calls = append(m.calls, gateNames...)
	m.mu.Unlock()
	return m.fn(ctx, gateNames, output)
}

type wfProgressCall struct {
	leaseToken string
	percentage int
	message    string
}

type wfEscalateCall struct {
	leaseToken string
	event      executor.EscalationEvent
}

type wfMockBackend struct {
	auditRecords  []executor.GateEvaluationRecord
	mu            sync.Mutex
	progressCalls []wfProgressCall
	failCalls     []string
	escalateCalls []wfEscalateCall
	completeCalls []string
}

func (m *wfMockBackend) AckTask(_ context.Context, _ string) error { return nil }
func (m *wfMockBackend) Progress(_ context.Context, leaseToken string, percentage int, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progressCalls = append(m.progressCalls, wfProgressCall{leaseToken, percentage, message})
	return nil
}
func (m *wfMockBackend) Complete(_ context.Context, leaseToken string, _ executor.RunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.completeCalls = append(m.completeCalls, leaseToken)
	return nil
}
func (m *wfMockBackend) Fail(_ context.Context, leaseToken string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failCalls = append(m.failCalls, leaseToken)
	return nil
}
func (m *wfMockBackend) Escalate(_ context.Context, leaseToken string, event executor.EscalationEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.escalateCalls = append(m.escalateCalls, wfEscalateCall{leaseToken, event})
	return nil
}

type wfMockProvisioner struct {
	mu           sync.Mutex
	provisioned  int
	cleanedUp    int
	provisionErr error
}

func (m *wfMockProvisioner) Provision(_ context.Context, _ executor.ProvisionOpts) (*executor.Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.provisionErr != nil {
		return nil, m.provisionErr
	}
	m.provisioned++
	return &executor.Workspace{ID: "test-ws", RootDir: "/tmp/test-ws", TaskID: "test-task"}, nil
}

func (m *wfMockProvisioner) Cleanup(_ context.Context, _ *executor.Workspace) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanedUp++
	return nil
}

// --- helpers ---

func newTestLease(processName string, startState, targetState string) executor.TaskLease {
	processYAML := ""
	if processName == fixture.DeliveryProcessName {
		processYAML = string(fixture.DeliveryProcessYAML)
	}
	return executor.TaskLease{Run: fixtureRun("test-lease-token", "1"), LeaseGeneration: "1",
		LeaseToken:     "test-lease-token",
		TaskID:         "test-task-123",
		TaskSpec:       json.RawMessage(`{"title":"test task"}`),
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			RevisionBudget: 2,
			GateNames:      []string{"draft_review", "quality_review"},
		},
		Workflow: &executor.WorkflowSpec{
			ProcessName: processName,
			ProcessYAML: processYAML,
			StartState:  startState,
			TargetState: targetState,
		},
	}
}

func approveResult(gateName string) *gate.RunResult {
	return &gate.RunResult{
		Accepted:       true,
		GateFamilyName: gateName,
		Results: []gate.GateResult{
			{Passed: true, GateName: gateName},
		},
	}
}

func rejectResult(gateName string, findings ...string) *gate.RunResult {
	violations := make([]gate.Violation, len(findings))
	for i, f := range findings {
		violations[i] = gate.Violation{Description: f, Severity: "high"}
	}
	return &gate.RunResult{
		Accepted:       false,
		GateFamilyName: gateName,
		Violations:     violations,
		Results: []gate.GateResult{
			{Passed: false, GateName: gateName, Violations: violations},
		},
	}
}

// --- tests ---

func TestWorkflowRunner_FullFlow(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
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

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease(fixture.DeliveryProcessName, "needs_draft", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	eng.mu.Lock()
	totalExec := eng.executeCalls
	eng.mu.Unlock()
	if totalExec < 2 {
		t.Errorf("expected at least 2 engine executions (design + impl), got %d", totalExec)
	}

	gr.mu.Lock()
	gateCalls := make([]string, len(gr.calls))
	copy(gateCalls, gr.calls)
	gr.mu.Unlock()
	hasDraftReview := false
	hasQualityReview := false
	for _, name := range gateCalls {
		if name == "draft_review" {
			hasDraftReview = true
		}
		if name == "quality_review" {
			hasQualityReview = true
		}
	}
	if !hasDraftReview {
		t.Error("expected draft_review gate to be called")
	}
	if !hasQualityReview {
		t.Error("expected quality_review gate to be called")
	}

	backend.mu.Lock()
	progressCount := len(backend.progressCalls)
	backend.mu.Unlock()
	if progressCount == 0 {
		t.Error("expected at least one progress call")
	}

	prov.mu.Lock()
	if prov.provisioned != 1 {
		t.Errorf("expected 1 provision call, got %d", prov.provisioned)
	}
	if prov.cleanedUp != 1 {
		t.Errorf("expected 1 cleanup call, got %d", prov.cleanedUp)
	}
	prov.mu.Unlock()
}

func TestWorkflowRunner_GateRejection(t *testing.T) {
	designAttempt := 0
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "draft_review" {
			designAttempt++
			if designAttempt == 1 {
				return rejectResult("draft_review", "missing risk assessment"), nil
			}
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

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease(fixture.DeliveryProcessName, "needs_draft", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	// Verify revision info was injected into the quest spec on retry.
	// For augmented specs (text+JSON), this appears as a text preamble.
	// For pure JSON specs, it would be a "revision" field.
	eng.mu.Lock()
	execCalls := eng.executeCalls
	taskSpecs := append([]json.RawMessage(nil), eng.taskSpecs...)
	eng.mu.Unlock()

	if execCalls < 2 {
		t.Errorf("expected at least 2 execute calls after gate rejection, got %d", execCalls)
	}
	if !taskSpecsContainRevision(taskSpecs, "missing risk assessment") {
		t.Fatal("expected revision context (JSON or text preamble) in quest spec after gate rejection")
	}
}

func taskSpecsContainRevision(taskSpecs []json.RawMessage, needle string) bool {
	for _, taskSpec := range taskSpecs {
		var spec map[string]any
		if err := json.Unmarshal(taskSpec, &spec); err == nil {
			revision, ok := spec["revision"].(map[string]any)
			if !ok {
				continue
			}
			findings, ok := revision["findings"].([]any)
			if !ok {
				continue
			}
			for _, raw := range findings {
				finding, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				message, _ := finding["message"].(string)
				if strings.Contains(message, needle) {
					return true
				}
			}
			continue
		}
		specStr := string(taskSpec)
		if strings.Contains(specStr, "REVISION") && strings.Contains(specStr, needle) {
			return true
		}
	}
	return false
}

func TestWorkflowRunner_Escalation(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return rejectResult(gateNames[0], "always fails"), nil
		}
		return rejectResult("unknown", "always fails"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease(fixture.DeliveryProcessName, "needs_draft", "completed")
	lease.Contract.RevisionBudget = 2

	err := runner.RunWorkflow(context.Background(), &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || handled.Reason != "workflow escalated" {
		t.Fatalf("RunWorkflow outcome = %v, want HandledRunError reason workflow escalated", err)
	}

	backend.mu.Lock()
	escCount := len(backend.escalateCalls)
	failCount := len(backend.failCalls)
	backend.mu.Unlock()

	if escCount == 0 {
		t.Error("expected at least one escalation call after budget exhausted")
	}
	if failCount != 0 {
		t.Errorf("expected no fail calls after budget exhausted escalation, got %d", failCount)
	}
}

func TestWorkflowRunner_MissingProcess(t *testing.T) {
	eng := &wfMockEngine{}
	gr := &wfMockGateRunner{fn: func(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult("test"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("nonexistent-process", "", "")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err == nil {
		t.Fatal("expected error for missing process definition")
	}
}

func TestWorkflowRunner_InlineYAML(t *testing.T) {
	inlineYAML := `
process:
  name: inline-test
  version: "1.0"
  description: "Minimal inline process"
states:
  - name: start
  - name: done
    terminal: true
    terminal_kind: success
initial: start
transitions:
  - from: start
    to: [done]
gates: {}
`
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "output"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("test"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("nonexistent-process", "start", "done")
	lease.Workflow.ProcessYAML = inlineYAML

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow with inline YAML returned error: %v", err)
	}
}

func TestWorkflowRunner_ContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	eng := &wfMockEngine{
		output: gate.StageOutput{Stage: "design", Data: "design artifact"},
	}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("test"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease(fixture.DeliveryProcessName, "needs_draft", "completed")

	err := runner.RunWorkflow(ctx, &lease)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled error, got: %v", err)
	}
}

func TestWorkflowRunner_WaitingForHumanStopsAndPreservesWorkspace(t *testing.T) {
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

	runner := coreworker.NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease(fixture.DeliveryProcessName, "checked", "waiting_for_human")

	err := runner.RunWorkflow(context.Background(), &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || handled.Reason != "state escalation" {
		t.Fatalf("RunWorkflow outcome = %v, want HandledRunError reason state escalation", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.completeCalls) != 0 {
		t.Fatalf("expected no complete call, got %d", len(backend.completeCalls))
	}
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalation call, got %d", len(backend.escalateCalls))
	}
	evt := backend.escalateCalls[0].event
	if evt.Reason != "WAITING_FOR_HUMAN" {
		t.Fatalf("expected WAITING_FOR_HUMAN reason, got %q", evt.Reason)
	}
	if evt.Metadata["worktree_path"] != "/tmp/test-ws" {
		t.Fatalf("expected worktree_path=/tmp/test-ws, got %q", evt.Metadata["worktree_path"])
	}

	prov.mu.Lock()
	defer prov.mu.Unlock()
	if prov.cleanedUp != 0 {
		t.Fatalf("expected workspace cleanup to be skipped, got %d cleanups", prov.cleanedUp)
	}
}

func (m *wfMockBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditRecords = append(m.auditRecords, record)
	return nil
}
