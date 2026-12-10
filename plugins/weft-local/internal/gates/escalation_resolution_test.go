package gates

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestEscalationResolutionCompleteGate_FailsWhenResolutionEvidenceMissing(t *testing.T) {
	g := NewEscalationResolutionCompleteGate()

	res, err := g.Check(context.Background(), gate.StageOutput{
		Data: EscalationResolutionInput{
			EscalationID:     "e1",
			ResolutionText:   "   ",
			ResolutionOption: -1,
			ResolvedBy:       "operator",
		},
	})
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Fatal("expected gate to fail when both resolution text and option are missing")
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 violation, got %d: %+v", len(res.Violations), res.Violations)
	}
	if res.Violations[0].Type != "resolution_missing" || res.Violations[0].Severity != "critical" {
		t.Fatalf("expected critical resolution_missing violation, got %+v", res.Violations[0])
	}
}

func TestEscalationResolutionCompleteGate_PassesWhenResolutionTextPresent(t *testing.T) {
	g := NewEscalationResolutionCompleteGate()

	res, err := g.Check(context.Background(), gate.StageOutput{
		Data: EscalationResolutionInput{
			EscalationID:     "e2",
			ResolutionText:   "Applied the approved workaround",
			ResolutionOption: -1,
			ResolvedBy:       "operator",
		},
	})
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("expected gate to pass, got violations: %+v", res.Violations)
	}
}

func TestEscalationResolutionCompleteGate_FailsWhenResolvedByMissing(t *testing.T) {
	g := NewEscalationResolutionCompleteGate()

	res, err := g.Check(context.Background(), gate.StageOutput{
		Data: EscalationResolutionInput{
			EscalationID:     "e3",
			ResolutionText:   "Handled manually",
			ResolutionOption: -1,
			ResolvedBy:       " ",
		},
	})
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Fatal("expected gate to fail when resolved_by is missing")
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 violation, got %d: %+v", len(res.Violations), res.Violations)
	}
	if res.Violations[0].Type != "resolved_by_missing" || res.Violations[0].Severity != "critical" {
		t.Fatalf("expected critical resolved_by_missing violation, got %+v", res.Violations[0])
	}
}
