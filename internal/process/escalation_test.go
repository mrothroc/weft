package process

import "testing"

// mockLister implements ExecutorLister for testing.
type mockLister struct {
	profiles []ExecutorProfile
}

func (m *mockLister) ListExecutorProfiles() []ExecutorProfile {
	return m.profiles
}

func TestEscalationMatchFound(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 2,
			Need:          "code_review",
			Strategy:      "different_engine",
			Message:       "Escalating to a different engine after repeated failures",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review", "design"}},
			{Name: "codex", Strengths: []string{"code_review", "testing"}},
		},
	}

	decision := ResolveEscalation(policies, "code_review", 2, "claude", lister)

	if !decision.Triggered {
		t.Fatal("expected escalation to be triggered")
	}
	if decision.TargetEngine != "codex" {
		t.Errorf("expected target engine %q, got %q", "codex", decision.TargetEngine)
	}
	if decision.Message != "Escalating to a different engine after repeated failures" {
		t.Errorf("unexpected message: %s", decision.Message)
	}
}

func TestEscalationNoMatchSingleEngine(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 2,
			Need:          "code_review",
			Strategy:      "different_engine",
			Message:       "Try a different engine",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review"}},
		},
	}

	decision := ResolveEscalation(policies, "code_review", 2, "claude", lister)

	if decision.Triggered {
		t.Fatal("expected escalation NOT to be triggered with only one engine (same as current)")
	}
	if decision.TargetEngine != "" {
		t.Errorf("expected empty target engine, got %q", decision.TargetEngine)
	}
}

func TestEscalationUnderThreshold(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 3,
			Need:          "code_review",
			Strategy:      "different_engine",
			Message:       "Try a different engine",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review"}},
			{Name: "codex", Strengths: []string{"code_review"}},
		},
	}

	decision := ResolveEscalation(policies, "code_review", 2, "claude", lister)

	if decision.Triggered || decision.TargetEngine != "" {
		t.Fatal("expected escalation NOT to be triggered when under threshold")
	}
}

func TestEscalationMatchingStrength(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "design_review",
			AfterAttempts: 1,
			Need:          "architecture",
			Strategy:      "matching_strength",
			Message:       "Need an architecture-capable engine",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review", "design"}},
			{Name: "codex", Strengths: []string{"code_review", "testing"}},
			{Name: "gemini", Strengths: []string{"architecture", "design"}},
		},
	}

	decision := ResolveEscalation(policies, "design_review", 1, "claude", lister)

	if !decision.Triggered {
		t.Fatal("expected escalation to be triggered")
	}
	if decision.TargetEngine != "gemini" {
		t.Errorf("expected target engine %q, got %q", "gemini", decision.TargetEngine)
	}
}

func TestEscalationMatchingStrengthNoMatchingCapability(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "design_review",
			AfterAttempts: 1,
			Need:          "architecture",
			Strategy:      "matching_strength",
			Message:       "Need an architecture-capable engine",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review", "design"}},
			{Name: "codex", Strengths: []string{"code_review", "testing"}},
		},
	}

	decision := ResolveEscalation(policies, "design_review", 1, "claude", lister)

	if decision.Triggered {
		t.Fatal("expected escalation NOT to be triggered when no engine has matching capability")
	}
}

func TestEscalationVerificationAllowsSameEngine(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 1,
			Need:          "verification",
			Strategy:      "verification",
			Message:       "Re-verify with a verification-capable engine",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review", "verification"}},
		},
	}

	decision := ResolveEscalation(policies, "code_review", 1, "claude", lister)

	if !decision.Triggered {
		t.Fatal("expected escalation to be triggered (verification allows same engine)")
	}
	if decision.TargetEngine != "claude" {
		t.Errorf("expected target engine %q (same engine), got %q", "claude", decision.TargetEngine)
	}
}

func TestEscalationNilLister(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 1,
			Need:          "code_review",
			Strategy:      "different_engine",
			Message:       "Try a different engine",
		},
	}

	decision := ResolveEscalation(policies, "code_review", 1, "claude", nil)

	if decision.Triggered {
		t.Fatal("expected escalation NOT to be triggered with nil lister")
	}
	if decision.TargetEngine != "" {
		t.Errorf("expected empty target engine, got %q", decision.TargetEngine)
	}
}

func TestEscalationGateNameMismatch(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 1,
			Need:          "code_review",
			Strategy:      "different_engine",
			Message:       "Try a different engine",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review"}},
			{Name: "codex", Strengths: []string{"code_review"}},
		},
	}

	decision := ResolveEscalation(policies, "design_review", 1, "claude", lister)

	if decision.Triggered {
		t.Fatal("expected escalation NOT to be triggered for non-matching gate")
	}
}

func TestEscalationEmptyPolicies(t *testing.T) {
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review"}},
		},
	}

	decision := ResolveEscalation(nil, "code_review", 5, "claude", lister)

	if decision.Triggered {
		t.Fatal("expected escalation NOT to be triggered with empty policies")
	}
}

func TestEscalationFirstMatchWins(t *testing.T) {
	policies := []EscalationPolicy{
		{
			Gate:          "code_review",
			AfterAttempts: 1,
			Need:          "code_review",
			Strategy:      "different_engine",
			Message:       "First policy",
		},
		{
			Gate:          "code_review",
			AfterAttempts: 1,
			Need:          "testing",
			Strategy:      "matching_strength",
			Message:       "Second policy",
		},
	}
	lister := &mockLister{
		profiles: []ExecutorProfile{
			{Name: "claude", Strengths: []string{"code_review"}},
			{Name: "codex", Strengths: []string{"code_review", "testing"}},
		},
	}

	decision := ResolveEscalation(policies, "code_review", 1, "claude", lister)

	if !decision.Triggered {
		t.Fatal("expected escalation to be triggered")
	}
	if decision.TargetEngine != "codex" {
		t.Errorf("expected target engine %q, got %q", "codex", decision.TargetEngine)
	}
	if decision.Message != "First policy" {
		t.Errorf("expected first policy message, got %q", decision.Message)
	}
}
