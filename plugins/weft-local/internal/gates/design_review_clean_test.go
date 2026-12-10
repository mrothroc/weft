package gates

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/gate"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestDesignReviewCleanGate_PassesWithCleanReviewAndPassingScore(t *testing.T) {
	g := NewDesignReviewCleanGate()

	res, err := g.Check(context.Background(), gate.StageOutput{
		Data: DesignApprovalInput{
			DesignID:       "d1",
			ReviewFindings: []pluginreview.Finding{{Severity: "info", Message: "looks good"}},
			Score:          95,
			Threshold:      90,
		},
	})
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("expected gate to pass, got violations: %+v", res.Violations)
	}
}

func TestDesignReviewCleanGate_FailsWhenActionableFindingsPresent(t *testing.T) {
	g := NewDesignReviewCleanGate()

	res, err := g.Check(context.Background(), gate.StageOutput{
		Data: DesignApprovalInput{
			DesignID: "d2",
			ReviewFindings: []pluginreview.Finding{
				{Severity: "warning", Message: "missing rollback plan"},
				{Severity: "info", Message: "minor naming note"},
			},
			Score:     100,
			Threshold: 90,
		},
	})
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Fatal("expected gate to fail when actionable findings are present")
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 violation, got %d: %+v", len(res.Violations), res.Violations)
	}
	if res.Violations[0].Type != "design_review" {
		t.Fatalf("expected design_review violation, got %+v", res.Violations[0])
	}
	if res.Violations[0].Severity != "medium" {
		t.Fatalf("expected medium severity for warning finding, got %+v", res.Violations[0])
	}
}

func TestDesignReviewCleanGate_FailsWhenScoreBelowThreshold(t *testing.T) {
	g := NewDesignReviewCleanGate()

	res, err := g.Check(context.Background(), gate.StageOutput{
		Data: DesignApprovalInput{
			DesignID:       "d3",
			ReviewFindings: nil,
			Score:          84.5,
			Threshold:      90,
		},
	})
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Fatal("expected gate to fail when score is below threshold")
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 violation, got %d: %+v", len(res.Violations), res.Violations)
	}
	if res.Violations[0].Type != "review_score" || res.Violations[0].Severity != "high" {
		t.Fatalf("expected high review_score violation, got %+v", res.Violations[0])
	}
}
