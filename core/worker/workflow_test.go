package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// neutralQuest mirrors the on-the-wire task-spec envelope the worker's prompt
// extractor consumes: the neutral {"task":{"id","title","description"}} shape
// (see core/worker/prompt_context.go). It is a test-local fixture so that
// core/worker tests can build a TaskSpec without importing the host module's
// internal/executor package — that upward dependency would break core's
// standalone-module build (cd core && GOWORK=off go test ./...).
type neutralQuest struct {
	Task struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"task"`
	Context struct {
		Extra map[string]any `json:"extra,omitempty"`
	} `json:"context"`
	AgentGuide string `json:"agent_guide,omitempty"`
}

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
	m.lastTaskSpec = make(json.RawMessage, len(lease.TaskSpec))
	copy(m.lastTaskSpec, lease.TaskSpec)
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
	rootDir      string
}

func (m *wfMockProvisioner) Provision(_ context.Context, _ executor.ProvisionOpts) (*executor.Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.provisionErr != nil {
		return nil, m.provisionErr
	}
	m.provisioned++
	rootDir := m.rootDir
	if rootDir == "" {
		rootDir = "/tmp/test-ws"
	}
	return &executor.Workspace{ID: "test-ws", RootDir: rootDir, TaskID: "test-task"}, nil
}

func (m *wfMockProvisioner) Cleanup(_ context.Context, _ *executor.Workspace) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanedUp++
	return nil
}

// --- helpers ---

// testProcessYAML is a minimal inline process definition used by tests
// that previously relied on the registered "software-engineering" workflow.
// It covers the state/transition/escalation structure the tests exercise
// without requiring a plugin import. The blank-import of
// plugins/weft-local/workflows (plugin_registration_test.go) was removed in
// R2 as part of the core-purity lockdown.
// testProcessYAML is a minimal inline process definition for core/worker
// tests. It mirrors the software-engineering workflow structure (states,
// transitions, escalation handlers, prompt templates, gate bindings) needed
// by the test suite. Injected via WorkflowSpec.ProcessYAML so no global
// plugin registry registration is required.
//
// Must satisfy:
//   - needs_design state has prompt_template containing "You are in the DESIGN
//     stage." and the {task_id}/{project_name} variables (prompt template test)
//   - in_progress → verified has 3 gate bindings so checkpoint-per-gate tests
//     observe save_count >= 2
const testProcessYAML = `
process:
  name: software-engineering
  version: "1.0"
  description: "Test fixture: minimal workflow for core/worker tests"

states:
  - name: needs_design
    executor_action: design
    prompt_template: |
      You are in the DESIGN stage. Do NOT write implementation code yet.

      Store the design by running:
        weft designs create --task-id {task_id} --content '<problem_analysis>...</problem_analysis>'

      Then submit it for review:
        weft designs review --task {task_id} --project-name {project_name}
  - name: design_ready
    escalation_state: escalated
  - name: ready_for_implementation
  - name: in_progress
    executor_action: implement
    escalation_state: escalated
  - name: verified
  - name: reviewing
  - name: waiting_for_human
    escalation_handler: waiting_for_human
  - name: escalated
    escalation_handler: escalated
  - name: blocked
  - name: completed
    terminal: true
    terminal_kind: success
  - name: cancelled
    terminal: true
    terminal_kind: failure

initial: needs_design

transitions:
  - from: needs_design
    to: [design_ready]
  - from: design_ready
    to: [ready_for_implementation, needs_design]
  - from: ready_for_implementation
    to: [in_progress]
  - from: in_progress
    to: [verified, reviewing, blocked]
  - from: verified
    to: [reviewing, escalated, waiting_for_human, in_progress]
  - from: reviewing
    to: [completed, escalated, in_progress]
  - from: waiting_for_human
    to: [in_progress]
  - from: escalated
    to: [in_progress]
  - from: blocked
    to: [needs_design]

universal_transitions: [cancelled]

gate_bindings:
  - transition: {from: design_ready, to: ready_for_implementation}
    gate: design_review
    auto: true
  - transition: {from: in_progress, to: verified}
    gate: verification
    auto: false
  - transition: {from: in_progress, to: verified}
    gate: acceptance_check
    auto: false
  - transition: {from: in_progress, to: verified}
    gate: code_review
    auto: false

gates:
  design_review:
    deterministic: [structural]
    stochastic: []
    dimensions:
      completeness: 0.50
      trade_off_analysis: 0.50
    threshold: 0.70
  code_review:
    deterministic: [static]
    stochastic: []
    dimensions:
      security: 0.50
      correctness: 0.50
    threshold: 0.70
  verification:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
  acceptance_check:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
`

func newTestLease(processName string, startState, targetState string) executor.TaskLease {
	var q neutralQuest
	q.Task.ID = "test-task-123"
	q.Task.Title = "test task"
	q.Task.Description = "Update core/worker/workflow.go so workflow prompts stay scoped to the assigned task."
	q.Context.Extra = map[string]any{"provider.context": "weft"}
	q.AgentGuide = "test guide"
	spec, _ := json.Marshal(q)

	wf := &executor.WorkflowSpec{
		ProcessName: processName,
		StartState:  startState,
		TargetState: targetState,
	}
	// Inject inline YAML for the "software-engineering" process so tests do not
	// depend on the global plugin registry (plugins/weft-local/workflows init).
	if processName == "software-engineering" {
		wf.ProcessYAML = testProcessYAML
	}

	return executor.TaskLease{Run: fixtureRun("test-lease-token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute,
		LeaseToken:     "test-lease-token",
		TaskID:         "test-task-123",
		TaskSpec:       spec,
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			RevisionBudget: 2,
			GateNames:      []string{"design_review", "code_review"},
		},
		Workflow: wf,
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")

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
	hasDesignReview := false
	hasCodeReview := false
	for _, name := range gateCalls {
		if name == "design_review" {
			hasDesignReview = true
		}
		if name == "code_review" {
			hasCodeReview = true
		}
	}
	if !hasDesignReview {
		t.Error("expected design_review gate to be called")
	}
	if !hasCodeReview {
		t.Error("expected code_review gate to be called")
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

func TestWorkflowRunner_UsesStatePromptTemplateFromProcessDefinition(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{rootDir: "/tmp/weft"}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")

	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	eng.mu.Lock()
	specStr := string(eng.taskSpecs[0])
	eng.mu.Unlock()

	if !strings.Contains(specStr, "You are in the DESIGN stage.") {
		t.Fatal("expected design prompt from process definition to be prepended")
	}
	if !strings.Contains(specStr, "Assigned Task ID: test-task-123") {
		t.Fatal("expected scope fence to include the task_id")
	}
	if !strings.Contains(specStr, "Assigned Task Title: test task") {
		t.Fatal("expected scope fence to include the task title")
	}
	if !strings.Contains(specStr, "--task-id test-task-123") {
		t.Fatal("expected task_id to be interpolated into the state prompt template")
	}
	if !strings.Contains(specStr, "--project-name weft") {
		t.Fatal("expected state prompt template variables to be interpolated")
	}
	if !strings.Contains(specStr, "Likely In-Scope Files/Packages:") || !strings.Contains(specStr, "core/worker/workflow.go") {
		t.Fatal("expected scope fence to include a derived in-scope path hint")
	}
	scopeIdx := strings.Index(specStr, workflowScopeFence)
	descIdx := strings.Index(specStr, "Update core/worker/workflow.go so workflow prompts stay scoped to the assigned task.")
	if scopeIdx == -1 || descIdx == -1 || scopeIdx >= descIdx {
		t.Fatal("expected scope fence to appear before the original task description")
	}
}

func TestWorkflowRunner_InterpolatesInlineStatePromptTemplate(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{rootDir: "/tmp/sample-project"}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("ignored", "work", "completed")
	lease.Workflow.ProcessYAML = `
process:
  name: custom
  version: "1.0"
states:
  - name: work
    executor_action: implement
    prompt_template: |
      Work task {task_id} in {project_name}.

  - name: completed
    terminal: true
    terminal_kind: success
initial: work
transitions:
  - from: work
    to: [completed]
`

	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	eng.mu.Lock()
	specStr := string(eng.lastTaskSpec)
	eng.mu.Unlock()

	if !strings.Contains(specStr, "Work task test-task-123 in sample-project.") {
		t.Fatalf("expected inline state prompt template to be interpolated, got %q", specStr)
	}
	if !strings.Contains(specStr, workflowScopeFence) {
		t.Fatalf("expected workflow scope fence in task spec, got %q", specStr)
	}
}

func TestWorkflowRunner_NoStatePromptTemplateStillAddsScopeFence(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{rootDir: "/tmp/custom"}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("ignored", "work", "completed")
	lease.Workflow.ProcessYAML = `
process:
  name: custom
  version: "1.0"
states:
  - name: work
    executor_action: implement
  - name: completed
    terminal: true
    terminal_kind: success
initial: work
transitions:
  - from: work
    to: [completed]
`

	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	eng.mu.Lock()
	got := string(eng.lastTaskSpec)
	eng.mu.Unlock()

	if !strings.Contains(got, workflowScopeFence) {
		t.Fatalf("expected task spec to include workflow scope fence, got %q", got)
	}
	if !strings.Contains(got, "Assigned Task ID: test-task-123") {
		t.Fatalf("expected task spec to include task id, got %q", got)
	}
	if !strings.Contains(got, "Assigned Task Title: test task") {
		t.Fatalf("expected task spec to include task title, got %q", got)
	}
	scopeIdx := strings.Index(got, workflowScopeFence)
	descIdx := strings.Index(got, "Update core/worker/workflow.go so workflow prompts stay scoped to the assigned task.")
	if scopeIdx == -1 || descIdx == -1 || scopeIdx >= descIdx {
		t.Fatalf("expected scope fence to appear before the original task description, got %q", got)
	}
}

func TestWorkflowRunner_GateRejection(t *testing.T) {
	designAttempt := 0
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "design_review" {
			designAttempt++
			if designAttempt == 1 {
				return rejectResult("design_review", "missing risk assessment"), nil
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	eng.mu.Lock()
	execCalls := eng.executeCalls
	taskSpecs := append([]json.RawMessage(nil), eng.taskSpecs...)
	eng.mu.Unlock()
	if execCalls < 2 {
		t.Errorf("expected at least 2 execute calls after gate rejection, got %d", execCalls)
	}
	if !taskSpecsContainRevision(taskSpecs, "missing risk assessment") {
		t.Fatal("expected revision context (JSON or text preamble) in task spec after gate rejection")
	}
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")
	lease.Contract.RevisionBudget = 2
	lease.Contract.Model = "small"

	err := runner.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	escalations := append([]wfEscalateCall(nil), backend.escalateCalls...)
	failCount := len(backend.failCalls)
	backend.mu.Unlock()

	if len(escalations) == 0 {
		t.Error("expected at least one escalation call after budget exhausted")
	}
	if failCount != 0 {
		t.Errorf("expected no fail calls after budget exhausted escalation, got %d", failCount)
	}

	// Every worker-created escalation records engine and model, including
	// the budget-exhaustion path.
	for _, call := range escalations {
		if got := call.event.Metadata["engine"]; got != lease.RequiredEngine {
			t.Errorf("metadata engine = %q, want %q (metadata %v)", got, lease.RequiredEngine, call.event.Metadata)
		}
		if got := call.event.Metadata["model"]; got != lease.Contract.Model {
			t.Errorf("metadata model = %q, want %q (metadata %v)", got, lease.Contract.Model, call.event.Metadata)
		}
		// The human-facing question names the engine and model separately, so
		// an engine is never presented as the model.
		if want := "Engine: " + lease.RequiredEngine + ". Model: " + lease.Contract.Model + "."; !strings.Contains(call.event.Question, want) {
			t.Errorf("question = %q, want it to contain %q", call.event.Question, want)
		}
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("nonexistent-process", "start", "done")
	lease.Workflow.ProcessYAML = inlineYAML

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow with inline YAML returned error: %v", err)
	}
}

func TestWorkflowRunner_DerivesWorkStatesFromProcessDefinition(t *testing.T) {
	inlineYAML := `
process:
  name: data-driven-work-state
  version: "1.0"
states:
  - name: draft_plan
    executor_action: implement
  - name: complete
    terminal: true
    terminal_kind: success
initial: draft_plan
transitions:
  - from: draft_plan
    to: [complete]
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("nonexistent-process", "", "")
	lease.Workflow.ProcessYAML = inlineYAML

	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("RunWorkflow with data-driven work state returned error: %v", err)
	}

	eng.mu.Lock()
	executeCalls := eng.executeCalls
	eng.mu.Unlock()
	if executeCalls != 1 {
		t.Fatalf("expected exactly 1 engine execution for YAML-defined work state, got %d", executeCalls)
	}

	backend.mu.Lock()
	completeCalls := len(backend.completeCalls)
	backend.mu.Unlock()
	if completeCalls != 1 {
		t.Fatalf("expected workflow completion for YAML-defined work state, got %d complete calls", completeCalls)
	}
}

func TestWorkflowRunner_LoadsNamedProcessFromWorkspaceDefinition(t *testing.T) {
	projectRoot := t.TempDir()
	workflowDir := filepath.Join(projectRoot, ".weft", "workflows")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	processYAML := `
process:
  name: workspace-process
  version: "1.0"
states:
  - name: draft_plan
    executor_action: implement
  - name: complete
    terminal: true
    terminal_kind: success
initial: draft_plan
transitions:
  - from: draft_plan
    to: [complete]
gates: {}
`
	if err := os.WriteFile(filepath.Join(workflowDir, "default.yaml"), []byte(processYAML), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "output"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("test"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{rootDir: projectRoot}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("nonexistent-process", "", "")

	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("RunWorkflow with workspace process definition returned error: %v", err)
	}

	eng.mu.Lock()
	executeCalls := eng.executeCalls
	eng.mu.Unlock()
	if executeCalls != 1 {
		t.Fatalf("expected exactly 1 engine execution for workspace-defined work state, got %d", executeCalls)
	}

	backend.mu.Lock()
	completeCalls := len(backend.completeCalls)
	backend.mu.Unlock()
	if completeCalls != 1 {
		t.Fatalf("expected workflow completion for workspace-defined process, got %d complete calls", completeCalls)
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")

	err := runner.RunWorkflow(ctx, &lease)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled error, got: %v", err)
	}
}

// TestWorkflowRunner_ProgressClampedDuringRevisionLoops verifies that when
// stageNum exceeds 10 (e.g. during revision loops), the progress percentage
// is clamped to 99 and never exceeds 100.
func TestWorkflowRunner_ProgressClampedDuringRevisionLoops(t *testing.T) {
	// Use a high revision budget so the workflow goes through many stages.
	designAttempt := 0
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "design_review" {
			designAttempt++
			// Reject the first 8 attempts so stageNum grows well past 10.
			if designAttempt <= 8 {
				return rejectResult("design_review", "needs work"), nil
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

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	lease := newTestLease("software-engineering", "needs_design", "completed")
	lease.Contract.RevisionBudget = 20 // high budget to allow many revisions

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	for i, pc := range backend.progressCalls {
		if pc.percentage > 100 {
			t.Errorf("progress call %d has percentage %d > 100", i, pc.percentage)
		}
		if pc.percentage > 99 {
			t.Errorf("progress call %d has percentage %d > 99 (should be clamped to 99 during state loop)", i, pc.percentage)
		}
		if pc.percentage < 0 {
			t.Errorf("progress call %d has percentage %d < 0", i, pc.percentage)
		}
	}

	// Verify we actually had enough stages to trigger the clamp.
	if len(backend.progressCalls) < 10 {
		t.Errorf("expected at least 10 progress calls to exercise clamping, got %d", len(backend.progressCalls))
	}
}

func (m *wfMockBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditRecords = append(m.auditRecords, record)
	return nil
}
