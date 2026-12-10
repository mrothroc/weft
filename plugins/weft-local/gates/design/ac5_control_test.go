package design_test

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/gates/plan"
	designgate "wefthq.dev/weft/plugins/weft-local/internal/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// TestAC5_FullCoverageEqualsScore is the control for the shared Pipeline.
// A fully-evaluated run must score identically to the legacy Score path.
func TestAC5_FullCoverageEqualsScore(t *testing.T) {
	findings := []review.Finding{
		{Category: "Completeness", Severity: "MEDIUM"},
		{Category: "Trade-off Analysis", Severity: "LOW"},
		{Category: "Actionability", Severity: "MEDIUM"},
		{Category: "Task Alignment", Severity: "INFO"},
		{Category: "Depth", Severity: "HIGH"},
		{Category: "Constraint Coverage", Severity: "LOW"},
	}
	evaluated := map[string]bool{}
	for _, d := range designgate.DesignDimensions {
		evaluated[d.Name] = true
	}
	outcome, err := review.ScoreWithCoverage(findings, designgate.DesignDimensions, review.Coverage{Evaluated: evaluated})
	if err != nil {
		t.Fatalf("ScoreWithCoverage: %v", err)
	}
	want := review.Score(findings, designgate.DesignDimensions)
	if outcome.Score != want {
		t.Fatalf("full coverage score = %v, want Score = %v", outcome.Score, want)
	}
	if len(outcome.Unevaluated) != 0 {
		t.Fatalf("full coverage produced unevaluated = %v", outcome.Unevaluated)
	}
}

// TestAC5_CodePipelineNeverOptsIn drives the code pipeline exactly as
// reviewadapter/code.go builds it. StaticGate does not implement
// CategoryDeclarer, so the run never opts in. "Unevaluated is empty" is also
// what an opted-in run that judged everything returns, so assert the field is
// nil — the value only a non-opted-in run produces — to separate the states.
func TestAC5_CodePipelineNeverOptsIn(t *testing.T) {
	input := code.CodeInput{
		Files: []code.CodeFile{{Path: "a.go", Content: "package main\n// TODO: fix\n"}},
	}
	pipeline := review.NewPipeline("local", code.CodeDimensions, code.DefaultThreshold, code.NewStaticGate())
	result, err := pipeline.Run(context.Background(), input)
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if result.Unevaluated != nil {
		t.Fatalf("code pipeline opted in: Unevaluated = %#v, want nil (StaticGate is not a CategoryDeclarer)", result.Unevaluated)
	}
	want := review.Score(result.Findings, code.CodeDimensions)
	if result.Score != want {
		t.Fatalf("code pipeline score = %v, want Score = %v", result.Score, want)
	}
}

// TestAC5_PlanSeverityCapIgnoresCoverage proves coverage does not touch
// severity-cap mode. A MEDIUM finding scores 3 regardless of whether the
// dimension is excluded, and the disposition follows the existing threshold.
func TestAC5_PlanSeverityCapIgnoresCoverage(t *testing.T) {
	findings := []review.Finding{{Category: "Plan Review", Severity: "MEDIUM"}}

	// Exclude the only dimension: coverage must be ignored in severity-cap mode.
	outcome, err := review.ScoreWithCoverage(findings, plan.PlanDimensions, review.Coverage{
		Evaluated: map[string]bool{},
		Reasons:   map[string]string{"Plan Review": review.ReasonNoGateRegistered},
	})
	if err != nil {
		t.Fatalf("ScoreWithCoverage: %v", err)
	}
	if outcome.Score != 3 {
		t.Fatalf("severity-cap MEDIUM score = %v, want 3", outcome.Score)
	}
	policy := review.ScoringPolicyFromDimensions(plan.PlanDimensions, plan.DefaultThreshold)
	if got := review.DeriveDispositionWithPolicy(outcome.Score, policy); got != review.DispositionApproved {
		t.Fatalf("severity-cap disposition = %s, want %s (score 3 <= threshold %v)", got, review.DispositionApproved, plan.DefaultThreshold)
	}
}
