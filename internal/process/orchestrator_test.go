package process

import (
	"context"
	"strings"
	"testing"
	"time"
)

// orchestratorYAML defines a process with gate bindings and preconditions
// for testing the Orchestrator.
const orchestratorYAML = `process:
  name: orchestrator-test
  version: "1.0"
  description: "Process for orchestrator tests"
states:
  - name: todo
  - name: claimed
  - name: needs_design
  - name: design_ready
  - name: ready_for_implementation
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
  - name: cancelled
    terminal: true
    terminal_kind: failure
  - name: blocked
initial: todo
transitions:
  - from: todo
    to: [claimed, needs_design, blocked]
  - from: claimed
    to: [in_progress, todo, blocked]
  - from: in_progress
    to: [completed, blocked, todo]
  - from: needs_design
    to: [design_ready, claimed]
  - from: design_ready
    to: [ready_for_implementation, needs_design]
  - from: ready_for_implementation
    to: [claimed, todo]
  - from: blocked
    to: [todo]
  - from: completed
    to: [todo]
  - from: cancelled
    to: [todo]
universal_transitions: [cancelled]
gate_bindings:
  - transition: {from: design_ready, to: ready_for_implementation}
    gate: structural
    auto: true
  - transition: {from: in_progress, to: completed}
    gate: static
    auto: false
preconditions:
  - transition: {from: in_progress, to: completed}
    check: approved_design_if_required
gates:
  structural:
    deterministic: [structural]
    threshold: 0.7
  static:
    deterministic: [static]
    threshold: 0.5
hints:
  transition.completed: "Task {task_id} completed. Nice work!"
  transition.in_progress: "Task {task_id} is now in progress."
params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`

// buildOrchestratorWithDeps parses the test YAML and constructs an
// Orchestrator from OrchestratorDeps. The withHints parameter controls whether
// HintResolver is wired (nil-safe test).
func buildOrchestratorWithDeps(t *testing.T, withHints bool, stores testStores, configure func(*OrchestratorDeps)) *Orchestrator {
	t.Helper()

	def, err := ParseProcessYAML([]byte(orchestratorYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, stores); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistryForProcess(def.Name)

	var hints *HintResolver
	if withHints {
		hints = NewHintResolver(def.Hints)
	}

	deps := OrchestratorDeps{
		Def:           def,
		SM:            sm,
		Preconditions: preconditions,
		Gates:         gates,
		Hints:         hints,
	}
	if configure != nil {
		configure(&deps)
	}
	orch, err := NewOrchestratorFromDeps(deps)
	if err != nil {
		t.Fatalf("NewOrchestratorFromDeps: %v", err)
	}
	return orch
}

// buildOrchestrator parses the test YAML and constructs an Orchestrator.
func buildOrchestrator(t *testing.T, withHints bool, stores testStores) *Orchestrator {
	t.Helper()
	return buildOrchestratorWithDeps(t, withHints, stores, nil)
}

func buildOrchestratorWithGateRouter(t *testing.T, router GateRouter) *Orchestrator {
	t.Helper()
	return buildOrchestratorWithDeps(t, false, testStores{}, func(deps *OrchestratorDeps) {
		deps.GateRouter = router
	})
}

func TestOrchestrator_ValidTransition_NoGate(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	task := &testTask{
		ID:     "task-1",
		Status: "todo",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Errorf("expected Allow=true, got false; reason: %s", dec.Reason)
	}
	if dec.Reason != "" {
		t.Errorf("expected empty Reason for allowed transition, got %q", dec.Reason)
	}
}

func TestOrchestrator_InvalidEdge(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	task := &testTask{
		ID:     "task-2",
		Status: "todo",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Error("expected Allow=false for invalid edge, got true")
	}
	if !strings.Contains(dec.Reason, "not allowed") {
		t.Errorf("expected reason to mention 'not allowed', got %q", dec.Reason)
	}
}

func TestOrchestrator_PreconditionFailure(t *testing.T) {
	// The approved_design_if_required precondition is bound on in_progress->completed.
	// A task that entered needs_design but has no approved review should fail.
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
		ReviewResultStore: &fakeReviewResultStore{hasApproved: false},
	}
	orch := buildOrchestrator(t, false, stores)

	task := &testTask{
		ID:     "task-3",
		Status: "in_progress",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Error("expected Allow=false when precondition fails, got true")
	}
	if !strings.Contains(dec.Reason, "no approved design review") {
		t.Errorf("expected reason to mention missing design review, got %q", dec.Reason)
	}
}

func TestOrchestrator_PreconditionPasses(t *testing.T) {
	// Task never entered needs_design, so the precondition passes trivially.
	stores := testStores{
		StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
	}
	orch := buildOrchestrator(t, false, stores)

	task := &testTask{
		ID:     "task-4",
		Status: "in_progress",
	}

	// in_progress->completed has an advisory gate (auto:false) and a
	// precondition. The precondition passes (no design history), and the
	// advisory gate should not block.
	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Errorf("expected Allow=true when precondition passes and gate is advisory, got false; reason: %s", dec.Reason)
	}
}

func TestOrchestrator_AutoGatedTransition_Rejected(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	task := &testTask{
		ID:     "task-5",
		Status: "design_ready",
	}

	// design_ready->ready_for_implementation is auto-gated by "structural".
	dec, err := orch.RequestTransition(context.Background(), task, "ready_for_implementation")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Error("expected Allow=false for auto-gated transition, got true")
	}
	if !strings.Contains(dec.Reason, "auto-gated") {
		t.Errorf("expected reason to mention 'auto-gated', got %q", dec.Reason)
	}
	if !strings.Contains(dec.Reason, "structural") {
		t.Errorf("expected reason to mention gate name 'structural', got %q", dec.Reason)
	}
}

func TestOrchestrator_AdvisoryGate_Allowed(t *testing.T) {
	// in_progress->completed has gate "static" with auto:false (advisory).
	// With no design history (precondition passes), it should be allowed.
	stores := testStores{
		StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
	}
	orch := buildOrchestrator(t, false, stores)

	task := &testTask{
		ID:     "task-6",
		Status: "in_progress",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Errorf("expected Allow=true for advisory gate, got false; reason: %s", dec.Reason)
	}
}

func TestOrchestrator_HintResolution(t *testing.T) {
	stores := testStores{
		StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
	}
	orch := buildOrchestrator(t, true, stores)

	task := &testTask{
		ID:     "task-7",
		Status: "in_progress",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
	}
	if dec.Hint != "Task task-7 completed. Nice work!" {
		t.Errorf("unexpected hint: %q", dec.Hint)
	}
}

func TestOrchestrator_NilHints(t *testing.T) {
	stores := testStores{
		StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
	}
	orch := buildOrchestrator(t, false, stores)

	task := &testTask{
		ID:     "task-8",
		Status: "in_progress",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Hint != "" {
		t.Errorf("expected empty hint when HintResolver is nil, got %q", dec.Hint)
	}
}

func TestOrchestrator_RunGate_KnownGate(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	cr, err := orch.RunGate(context.Background(), "structural", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result := fromCoreResult(t, cr)
	if result.Source != "structural" {
		t.Errorf("expected Source %q, got %q", "structural", result.Source)
	}
	if result.Disposition != "pending" {
		t.Errorf("expected Disposition %q, got %q", "pending", result.Disposition)
	}
}

func TestOrchestrator_RunGate_UnknownGate(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	_, err := orch.RunGate(context.Background(), "nonexistent", nil)
	if err == nil {
		t.Fatal("expected error for unknown gate, got nil")
	}
	if !strings.Contains(err.Error(), "unknown gate") {
		t.Errorf("expected error to mention 'unknown gate', got %q", err.Error())
	}
}

func TestOrchestrator_SameStateTransition(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	task := &testTask{
		ID:     "task-9",
		Status: "todo",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "todo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Error("expected Allow=false for same-state transition, got true")
	}
}

func TestOrchestrator_UnknownState(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	task := &testTask{
		ID:     "task-10",
		Status: "todo",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "nonexistent_state")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Error("expected Allow=false for unknown target state, got true")
	}
}

func TestOrchestrator_ResolveHint_WithHints(t *testing.T) {
	orch := buildOrchestrator(t, true, testStores{})

	got := orch.ResolveHint("transition.completed", map[string]string{"task_id": "T-42"})
	want := "Task T-42 completed. Nice work!"
	if got != want {
		t.Errorf("ResolveHint() = %q, want %q", got, want)
	}
}

func TestOrchestrator_ResolveHint_NilHintResolver(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	got := orch.ResolveHint("transition.completed", map[string]string{"task_id": "T-1"})
	if got != "" {
		t.Errorf("ResolveHint() with nil resolver = %q, want empty string", got)
	}
}

func TestOrchestrator_ResolveHint_UnknownKey(t *testing.T) {
	orch := buildOrchestrator(t, true, testStores{})

	got := orch.ResolveHint("task.create", map[string]string{"task_id": "T-1"})
	if got != "" {
		t.Errorf("ResolveHint() with unknown key = %q, want empty string", got)
	}
}

func TestOrchestrator_ResolveHint_VariableInterpolation(t *testing.T) {
	orch := buildOrchestrator(t, true, testStores{})

	got := orch.ResolveHint("transition.in_progress", map[string]string{"task_id": "T-99"})
	want := "Task T-99 is now in progress."
	if got != want {
		t.Errorf("ResolveHint() = %q, want %q", got, want)
	}
}

func TestOrchestrator_Params(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	params := orch.Params()
	if params.ClaimTimeout != 30*time.Minute {
		t.Errorf("Params().ClaimTimeout = %v, want 30m", params.ClaimTimeout)
	}
	if params.MaxAttempts != 3 {
		t.Errorf("Params().MaxAttempts = %d, want 3", params.MaxAttempts)
	}
	if params.PoisonTaskEscalation != false {
		t.Errorf("Params().PoisonTaskEscalation = %v, want false", params.PoisonTaskEscalation)
	}
}

// --- Escalation wiring tests ---

// orchestratorEscalationYAML adds escalation policies to the base process definition.
const orchestratorEscalationYAML = `process:
  name: orchestrator-escalation-test
  version: "1.0"
  description: "Process for orchestrator escalation tests"
states:
  - name: todo
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
initial: todo
transitions:
  - from: todo
    to: [in_progress]
  - from: in_progress
    to: [completed]
gates:
  code_review:
    deterministic: [static]
    threshold: 0.5
escalation:
  - gate: code_review
    after_attempts: 2
    need: code_review
    strategy: different_engine
    message: "Escalating after repeated code review failures"
params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`

// buildEscalationOrchestrator parses the escalation YAML and constructs an Orchestrator.
func buildEscalationOrchestrator(t *testing.T, lister ExecutorLister) *Orchestrator {
	t.Helper()

	def, err := ParseProcessYAML([]byte(orchestratorEscalationYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()

	orch, err := NewOrchestratorFromDeps(OrchestratorDeps{
		Def:            def,
		SM:             sm,
		Preconditions:  preconditions,
		Gates:          gates,
		ExecutorLister: lister,
	})
	if err != nil {
		t.Fatalf("NewOrchestratorFromDeps: %v", err)
	}
	return orch
}

func TestOrchestrator_Escalation_Triggered(t *testing.T) {
	orch := buildEscalationOrchestrator(t, &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review", "design"}},
			{Name: "codex", Strengths: []string{"code_review", "testing"}},
		},
	})

	dec := orch.CheckEscalation("code_review", 3, "claude")
	if !dec.Triggered {
		t.Fatal("expected Triggered=true, got false")
	}
	if dec.TargetEngine != "codex" {
		t.Errorf("TargetEngine = %q, want %q", dec.TargetEngine, "codex")
	}
	if dec.Message != "Escalating after repeated code review failures" {
		t.Errorf("Message = %q, want %q", dec.Message, "Escalating after repeated code review failures")
	}
}

func TestOrchestrator_Escalation_Inert(t *testing.T) {
	orch := buildEscalationOrchestrator(t, nil)
	// No ExecutorLister configured — lister is nil.

	dec := orch.CheckEscalation("code_review", 3, "claude")
	if dec.Triggered {
		t.Error("expected Triggered=false when no executor lister is set, got true")
	}
	if dec.TargetEngine != "" {
		t.Errorf("expected empty TargetEngine, got %q", dec.TargetEngine)
	}
}

func TestOrchestrator_Escalation_BelowThreshold(t *testing.T) {
	orch := buildEscalationOrchestrator(t, &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review"}},
			{Name: "codex", Strengths: []string{"code_review"}},
		},
	})

	// Policy requires after_attempts=2, but we only have 1 attempt.
	dec := orch.CheckEscalation("code_review", 1, "claude")
	if dec.Triggered {
		t.Error("expected Triggered=false when below attempt threshold, got true")
	}
	if dec.TargetEngine != "" {
		t.Errorf("expected empty TargetEngine, got %q", dec.TargetEngine)
	}
}

// --- regression: NewOrchestrator validates mandatory deps ---

// TestNewOrchestrator_NilMandatoryDeps_PanicsDescriptively asserts that
// constructing an Orchestrator with any nil mandatory dependency panics with
// a descriptive message at construction time, not at the first transition
// request. Previously a nil dep would silently be accepted at construction
// and then surface as an opaque nil-pointer trace at the first RequestTransition
// call.
func TestNewOrchestrator_NilMandatoryDeps_PanicsDescriptively(t *testing.T) {
	def, err := ParseProcessYAML([]byte(orchestratorYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistryForProcess(def.Name)

	cases := []struct {
		name      string
		def       *ProcessDefinition
		sm        *StateMachine
		precond   *PreconditionRegistry
		gates     *GateRegistry
		wantToken string
	}{
		{name: "nil def", def: nil, sm: sm, precond: preconditions, gates: gates, wantToken: "def"},
		{name: "nil sm", def: def, sm: nil, precond: preconditions, gates: gates, wantToken: "sm"},
		{name: "nil preconditions", def: def, sm: sm, precond: nil, gates: gates, wantToken: "preconditions"},
		{name: "nil gates", def: def, sm: sm, precond: preconditions, gates: nil, wantToken: "gates"},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatalf("expected panic for %s, got none", tc.name)
				}
				msg, ok := r.(string)
				if !ok {
					t.Fatalf("expected string panic, got %T (%v)", r, r)
				}
				if !strings.Contains(msg, "process.NewOrchestrator") {
					t.Errorf("panic message %q missing constructor prefix", msg)
				}
				if !strings.Contains(msg, tc.wantToken) {
					t.Errorf("panic message %q missing dep name %q", msg, tc.wantToken)
				}
			}()
			_ = NewOrchestrator(tc.def, tc.sm, tc.precond, tc.gates, nil)
		})
	}
}

func TestNewOrchestratorFromDeps_MissingRequired(t *testing.T) {
	def, err := ParseProcessYAML([]byte(orchestratorYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	base := OrchestratorDeps{
		Def:           def,
		SM:            NewStateMachine(def),
		Preconditions: NewPreconditionRegistry(),
		Gates:         newPopulatedRegistryForProcess(def.Name),
	}

	cases := []struct {
		name    string
		mutate  func(*OrchestratorDeps)
		wantErr string
	}{
		{
			name:    "missing def",
			mutate:  func(deps *OrchestratorDeps) { deps.Def = nil },
			wantErr: "Def (*ProcessDefinition) is required",
		},
		{
			name:    "missing state machine",
			mutate:  func(deps *OrchestratorDeps) { deps.SM = nil },
			wantErr: "SM (*StateMachine) is required",
		},
		{
			name:    "missing preconditions",
			mutate:  func(deps *OrchestratorDeps) { deps.Preconditions = nil },
			wantErr: "Preconditions (*PreconditionRegistry) is required",
		},
		{
			name:    "missing gates",
			mutate:  func(deps *OrchestratorDeps) { deps.Gates = nil },
			wantErr: "Gates (*GateRegistry) is required",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			deps := base
			tc.mutate(&deps)
			_, err := NewOrchestratorFromDeps(deps)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), "process.NewOrchestratorFromDeps") {
				t.Errorf("error %q missing constructor prefix", err.Error())
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q missing %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestNewOrchestratorFromDeps_OptionalGateRouterWired(t *testing.T) {
	router := &fakeGateRouter{
		hasProvider: true,
		review: &testGateResult{
			Source:      "cloud:code-review",
			Disposition: "APPROVED",
			Summary:     "routed",
		},
	}
	orch := buildOrchestratorWithDeps(t, false, testStores{}, func(deps *OrchestratorDeps) {
		deps.Gates.RegisterCloudGates("code-review")
		deps.GateRouter = router
	})

	cr, err := orch.RunGate(context.Background(), "code-review", nil)
	if err != nil {
		t.Fatalf("RunGate: %v", err)
	}
	if router.lastReq == nil {
		t.Fatal("expected GateRouter to receive request")
	}
	if router.lastReq.GateName != "code-review" {
		t.Errorf("GateName = %q, want code-review", router.lastReq.GateName)
	}
	result := fromCoreResult(t, cr)
	if result.Disposition != "APPROVED" {
		t.Errorf("Disposition = %q, want APPROVED", result.Disposition)
	}
}

// TestNewOrchestrator_NilHints_OK confirms that hints is the only optional
// dep — passing nil must not panic.
func TestNewOrchestrator_NilHints_OK(t *testing.T) {
	def, err := ParseProcessYAML([]byte(orchestratorYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistryForProcess(def.Name)

	orch := NewOrchestrator(def, sm, preconditions, gates, nil)
	if orch == nil {
		t.Fatal("expected non-nil orchestrator with nil hints")
	}
}

// --- Fake stores for precondition testing ---

// fakeStatusLogStore and fakeReviewResultStore are declared in preconditions_test.go
// (same package). They satisfy testStatusLogStoreIface / testReviewResultStoreIface.
