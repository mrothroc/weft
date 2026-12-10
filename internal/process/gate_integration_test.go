package process

import (
	"context"
	"strings"
	"testing"
)

// buildSEGateOrchestrator constructs an Orchestrator from the embedded
// software-engineering.yaml process definition with custom testStores.
// This is the integration-level helper for gate and precondition tests. The SE
// process has:
//   - gate_bindings: design_ready->ready_for_implementation (design_review, auto:true)
//   - gate_bindings: in_progress->completed (code_review, auto:false)
//   - preconditions: claimed->in_progress (approved_design_if_required)
func buildSEGateOrchestrator(t *testing.T, stores testStores) *Orchestrator {
	t.Helper()

	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML(SE): %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, stores); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()

	return NewOrchestrator(def, sm, preconditions, gates, nil)
}

// TestAutoGatedTransitionBlocked verifies that the design_ready->ready_for_implementation
// transition is rejected because the SE process binds it to the design_review
// gate with auto:true. Agents cannot request auto-gated transitions directly.
func TestAutoGatedTransitionBlocked(t *testing.T) {
	orch := buildSEGateOrchestrator(t, testStores{})

	task := &testTask{
		ID:     "task-gate-1",
		Status: "design_ready",
	}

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
	if !strings.Contains(dec.Reason, "design_review") {
		t.Errorf("expected reason to mention gate name 'design_review', got %q", dec.Reason)
	}
}

// TestAdvisoryGateTransitionAllowed verifies that the in_progress->verified
// transition is allowed despite the code_review gate binding because it is
// advisory (auto:false). The precondition approved_design_if_required also
// applies on claimed->in_progress, NOT in_progress->verified, so it does
// not interfere here.
func TestAdvisoryGateTransitionAllowed(t *testing.T) {
	stores := testStores{
		StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
	}
	orch := buildSEGateOrchestrator(t, stores)

	task := &testTask{
		ID:     "task-gate-2",
		Status: "in_progress",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "verified")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Errorf("expected Allow=true for advisory gate (auto:false), got false; reason: %s", dec.Reason)
	}
}

// TestPreconditionBlocks_NeedsDesignWithoutApprovedDesign verifies that a task
// which entered the design path (needs_design) but has no approved design
// review is blocked from transitioning claimed->in_progress.
func TestPreconditionBlocks_NeedsDesignWithoutApprovedDesign(t *testing.T) {
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
		ReviewResultStore: &fakeReviewResultStore{hasApproved: false},
	}
	orch := buildSEGateOrchestrator(t, stores)

	task := &testTask{
		ID:     "task-gate-3",
		Status: "claimed",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "in_progress")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Error("expected Allow=false when design was entered but not approved, got true")
	}
	if !strings.Contains(dec.Reason, "approved design") {
		t.Errorf("expected reason to mention 'approved design', got %q", dec.Reason)
	}
}

// TestPreconditionPasses_NeedsDesignWithApprovedDesign verifies that a task
// which entered the design path AND has an approved design review is allowed
// to transition from claimed->in_progress.
func TestPreconditionPasses_NeedsDesignWithApprovedDesign(t *testing.T) {
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
		ReviewResultStore: &fakeReviewResultStore{hasApproved: true},
	}
	orch := buildSEGateOrchestrator(t, stores)

	task := &testTask{
		ID:     "task-gate-4",
		Status: "claimed",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "in_progress")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Errorf("expected Allow=true when design is approved, got false; reason: %s", dec.Reason)
	}
}

// TestPreconditionPasses_NeverInNeedsDesign verifies that a task which never
// entered the design path (todo->claimed->in_progress) passes the
// approved_design_if_required precondition unconditionally.
func TestPreconditionPasses_NeverInNeedsDesign(t *testing.T) {
	stores := testStores{
		StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
	}
	orch := buildSEGateOrchestrator(t, stores)

	task := &testTask{
		ID:     "task-gate-5",
		Status: "claimed",
	}

	dec, err := orch.RequestTransition(context.Background(), task, "in_progress")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Errorf("expected Allow=true when task never entered needs_design, got false; reason: %s", dec.Reason)
	}
}

// TestRunGate_KnownGate verifies that RunGate returns a pending result for a
// gate name that is registered in the GateRegistry. The SE process defines
// gate pipelines (design_review, code_review, plan_review) which reference
// deterministic gates (structural, static, completeness). The GateRegistry
// stores individual gate implementations, so we test with "structural" which
// is a registered deterministic gate.
func TestRunGate_KnownGate(t *testing.T) {
	orch := buildSEGateOrchestrator(t, testStores{})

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

// TestRunGate_UnknownGate verifies that RunGate returns an error for a gate
// name that is not registered in the GateRegistry.
func TestRunGate_UnknownGate(t *testing.T) {
	orch := buildSEGateOrchestrator(t, testStores{})

	_, err := orch.RunGate(context.Background(), "nonexistent", nil)
	if err == nil {
		t.Fatal("expected error for unknown gate, got nil")
	}
	if !strings.Contains(err.Error(), "unknown gate") {
		t.Errorf("expected error to mention 'unknown gate', got %q", err.Error())
	}
}

// Ensure the fake stores satisfy the neutral test store interfaces at compile time.
var _ testStatusLogStoreIface = (*fakeStatusLogStore)(nil)
var _ testReviewResultStoreIface = (*fakeReviewResultStore)(nil)
