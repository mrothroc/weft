package process

import (
	"testing"
)

// mockExecutorLister implements ExecutorLister for testing.
type mockExecutorLister struct {
	profiles []ExecutorProfile
}

func (m *mockExecutorLister) ListExecutorProfiles() []ExecutorProfile {
	return m.profiles
}

func buildSoftwareEngineeringOrchestrator(t *testing.T, lister ExecutorLister) *Orchestrator {
	t.Helper()

	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()
	hints := NewHintResolver(def.Hints)

	orch, err := NewOrchestratorFromDeps(OrchestratorDeps{
		Def:            def,
		SM:             sm,
		Preconditions:  preconditions,
		Gates:          gates,
		Hints:          hints,
		ExecutorLister: lister,
	})
	if err != nil {
		t.Fatalf("NewOrchestratorFromDeps: %v", err)
	}
	return orch
}

// TestE2E_EscalationInert verifies that escalation does NOT trigger when only
// one executor is available (the current engine). Even though the attempt count
// meets the threshold, the "different_engine" strategy finds no alternative.
func TestE2E_EscalationInert(t *testing.T) {
	// Only one executor: claude. Since the current engine IS claude,
	// the "different_engine" strategy cannot find an alternative.
	orch := buildSoftwareEngineeringOrchestrator(t, &mockExecutorLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"implementation"}},
		},
	})

	decision := orch.CheckEscalation("code_review", 3, "claude")

	if decision.Triggered {
		t.Errorf("expected escalation NOT triggered with single executor, got Triggered=true (TargetEngine=%q)", decision.TargetEngine)
	}
	if decision.TargetEngine != "" {
		t.Errorf("expected empty TargetEngine, got %q", decision.TargetEngine)
	}
}

// TestE2E_EscalationActive verifies that escalation triggers when two executors
// are available and the attempt count meets the threshold. The "different_engine"
// strategy selects the other executor.
func TestE2E_EscalationActive(t *testing.T) {
	// Two executors: claude (current) and codex (alternative).
	orch := buildSoftwareEngineeringOrchestrator(t, &mockExecutorLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"implementation", "design"}},
			{Name: "codex", Strengths: []string{"debugging", "exploration"}},
		},
	})

	decision := orch.CheckEscalation("code_review", 3, "claude")

	if !decision.Triggered {
		t.Fatal("expected escalation triggered with two executors, got Triggered=false")
	}
	if decision.TargetEngine != "codex" {
		t.Errorf("expected TargetEngine=%q, got %q", "codex", decision.TargetEngine)
	}
	if decision.Message == "" {
		t.Error("expected non-empty Message, got empty")
	}
}

// TestE2E_EscalationBelowThreshold verifies that escalation does NOT trigger
// when the attempt count is below the policy threshold, even with multiple
// executors available.
func TestE2E_EscalationBelowThreshold(t *testing.T) {
	orch := buildSoftwareEngineeringOrchestrator(t, &mockExecutorLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"implementation", "design"}},
			{Name: "codex", Strengths: []string{"debugging", "exploration"}},
		},
	})

	// code_review policy requires after_attempts: 3, so 2 should not trigger.
	decision := orch.CheckEscalation("code_review", 2, "claude")

	if decision.Triggered {
		t.Errorf("expected escalation NOT triggered below threshold (2 < 3), got Triggered=true (TargetEngine=%q)", decision.TargetEngine)
	}
}

// TestE2E_EscalationDesignReview verifies the design_review escalation policy
// (after_attempts: 2) also works end-to-end through the Orchestrator.
func TestE2E_EscalationDesignReview(t *testing.T) {
	orch := buildSoftwareEngineeringOrchestrator(t, &mockExecutorLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"implementation", "design"}},
			{Name: "codex", Strengths: []string{"debugging", "exploration"}},
		},
	})

	// design_review after_attempts: 2, strategy: different_engine
	t.Run("at_threshold", func(t *testing.T) {
		decision := orch.CheckEscalation("design_review", 2, "claude")
		if !decision.Triggered {
			t.Fatal("expected escalation triggered for design_review at threshold 2")
		}
		if decision.TargetEngine != "codex" {
			t.Errorf("expected TargetEngine=%q, got %q", "codex", decision.TargetEngine)
		}
	})

	t.Run("below_threshold", func(t *testing.T) {
		decision := orch.CheckEscalation("design_review", 1, "claude")
		if decision.Triggered {
			t.Error("expected escalation NOT triggered for design_review below threshold (1 < 2)")
		}
	})
}

// TestE2E_EscalationNilLister verifies that CheckEscalation is safe (inert)
// when no ExecutorLister has been configured on the Orchestrator.
func TestE2E_EscalationNilLister(t *testing.T) {
	orch := buildSoftwareEngineeringOrchestrator(t, nil)
	// Deliberately do NOT configure an ExecutorLister — lister stays nil.

	decision := orch.CheckEscalation("code_review", 3, "claude")

	if decision.Triggered {
		t.Error("expected escalation NOT triggered with nil lister, got Triggered=true")
	}
}
