package design_test

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/gates/design"
	designgate "wefthq.dev/weft/plugins/weft-local/internal/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// TestAC1_UnevaluatedWeightFlipsDisposition is the AC1 mutation proof.
// It builds an explicit arithmetic compatibility pipeline and must FAIL on the
// score and disposition assertions, not on a missing type.
//
// Empty findings do not discriminate: with no penalty, old Score and the
// renormalized score are both 100. This fixture lands in the band where they
// diverge. StructuralGate (structure.go) emits exactly three findings when
// every required section is present, one of them is whitespace-only, and the
// two subsections are absent:
//
//	proposed_solution present, no alternatives_considered -> MEDIUM Trade-off Analysis
//	implementation_plan present, no phases                -> MEDIUM Actionability
//	one required section present but whitespace-only      -> HIGH Depth
//
// No section is absent, so the CRITICAL Completeness finding does not fire.
// The document text avoids SecurityHeuristicGate signals, so the CRITICAL
// Security finding does not fire either. IsBlockingDesignFinding therefore
// cannot mask the score.
//
// Old score = (1 - P) * 100, where P is the weighted penalty over every
// dimension, and the two unevaluated dimensions contribute 0 penalty and their
// full weight. New score = ((evaluatedWeight - P) / evaluatedWeight) * 100.
// They coincide only at P = 0. The expected value is derived here from
// DesignDimensions and SeverityCost so a weight change fails the fixture
// rather than rotting a literal.
func TestAC1_UnevaluatedWeightFlipsDisposition(t *testing.T) {
	const (
		taskAlignment      = "Task Alignment"
		constraintCoverage = "Constraint Coverage"
		security           = "Security"
		tradeoff           = "Trade-off Analysis"
		actionability      = "Actionability"
		depth              = "Depth"
	)
	intended := []struct {
		category string
		severity string
	}{
		{tradeoff, "MEDIUM"},
		{actionability, "MEDIUM"},
		{depth, "HIGH"},
	}

	doc := ac1DesignDocument()
	pipeline := newScoringTestPipeline("local")
	result, err := pipeline.Run(context.Background(), design.DesignInput{Document: doc, ProjectID: "project", TaskID: "ac1"})
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if result == nil {
		t.Fatal("pipeline.Run returned nil result; a score assertion would not be evidence")
	}

	// Fixture integrity. Two different penalty sets can land on the same score.
	// If StructuralGate emits a fourth finding, or a different severity, stop.
	if got, want := len(result.Findings), len(intended); got != want {
		t.Fatalf("AC1 fixture drifted: got %d findings, want %d (%s). Refusing to score a different P.", got, want, formatFindings(result.Findings))
	}
	seen := map[string]string{}
	for _, f := range result.Findings {
		if prev, ok := seen[f.Category]; ok {
			t.Fatalf("AC1 fixture drifted: duplicate category %q (%s then %s)", f.Category, prev, f.Severity)
		}
		seen[f.Category] = f.Severity
	}
	for _, want := range intended {
		got, ok := seen[want.category]
		if !ok || got != want.severity {
			t.Fatalf("AC1 fixture drifted: category %q severity = %q, want %q; findings: %s", want.category, got, want.severity, formatFindings(result.Findings))
		}
	}

	weights := dimensionWeights(t, designgate.DesignDimensions)

	// The unevaluated set is read from the RESULT, not assumed. On the factory
	// path three dimensions are unjudged: Task Alignment (no gate registered),
	// Constraint Coverage (no eligible KB decisions) and Security (a no-hit heuristic run records
	// ReasonNoSecurityFinding; a clean keyword pass is not a judgement, so
	// Security can lower a score but never adds free credit). The fixture has no
	// Security finding, so the expected set is exactly these three.
	wantUnevaluated := map[string]string{
		taskAlignment:      review.ReasonNoGateRegistered,
		constraintCoverage: review.ReasonNoKBDecisionsFound,
		security:           review.ReasonNoSecurityFinding,
	}
	unevaluated := map[string]string{}
	for _, u := range result.Unevaluated {
		if _, dup := unevaluated[u.Name]; dup {
			t.Fatalf("AC1: duplicate unevaluated dimension %q", u.Name)
		}
		unevaluated[u.Name] = u.Reason
	}
	if len(unevaluated) != len(wantUnevaluated) {
		t.Fatalf("AC1: unevaluated = %v, want exactly %v", unevaluated, wantUnevaluated)
	}
	for name, reason := range wantUnevaluated {
		if got := unevaluated[name]; got != reason {
			t.Fatalf("AC1: unevaluated[%q] = %q, want %q", name, got, reason)
		}
	}

	var unevaluatedWeight, evaluatedWeight float64
	for name, w := range weights {
		if _, ok := unevaluated[name]; ok {
			unevaluatedWeight += w
		} else {
			evaluatedWeight += w
		}
	}
	if unevaluatedWeight == 0 || evaluatedWeight == 0 {
		t.Fatalf("AC1 fixture degenerated: unevaluated %v evaluated %v", unevaluatedWeight, evaluatedWeight)
	}

	var penalty float64
	for _, item := range intended {
		cost, ok := review.SeverityCostOf(item.severity)
		if !ok {
			t.Fatalf("AC1 fixture: no SeverityCost for %s", item.severity)
		}
		w, ok := weights[item.category]
		if !ok {
			t.Fatalf("AC1 fixture: %q is not a DesignDimensions name", item.category)
		}
		penalty += cost * w
	}
	if penalty == 0 {
		t.Fatal("AC1 fixture degenerated: weighted penalty is 0, the one input where old and new scores coincide")
	}

	// Provenance, not a bare literal. Old awards the unevaluated weight in full
	// because those categories have no findings. New drops that weight from
	// both numerator and denominator.
	oldScore := (1.0 - penalty) * 100
	newScore := ((evaluatedWeight - penalty) / evaluatedWeight) * 100
	if oldScore == newScore {
		t.Fatalf("AC1 fixture does not discriminate: old %v == new %v at penalty %v", oldScore, newScore, penalty)
	}
	policy := review.ScoringPolicyFromDimensions(designgate.DesignDimensions, designgate.DefaultThreshold)
	if got := review.DeriveDispositionWithPolicy(oldScore, policy); got != review.DispositionApproved {
		t.Fatalf("AC1 fixture left the flip band: old score %v is already %s at threshold %v", oldScore, got, policy.Threshold)
	}
	if got := review.DeriveDispositionWithPolicy(newScore, policy); got != review.DispositionNeedsRevision {
		t.Fatalf("AC1 fixture left the flip band: new score %v is %s, want NEEDS_REVISION", newScore, got)
	}

	// Positive control: the same findings scored by today's Score equal the old
	// formula. If this fails, the assertion below is not measuring the defect.
	direct := review.Score(result.Findings, designgate.DesignDimensions)
	if !ac1FloatsEqual(direct, oldScore) {
		t.Fatalf("positive control failed: Score(findings, DesignDimensions) = %v, want old formula %v", direct, oldScore)
	}

	if !ac1FloatsEqual(result.Score, newScore) {
		t.Fatalf("AC1: pipeline score = %v, want renormalized %v (old formula %v, penalty %v, evaluated weight %v, unevaluated weight %v). Unevaluated dimensions %v were awarded full weight for nothing judged.", result.Score, newScore, oldScore, penalty, evaluatedWeight, unevaluatedWeight, unevaluated)
	}
	if result.Disposition != review.DispositionNeedsRevision {
		t.Fatalf("AC1: disposition = %s, want %s (score %v, threshold %v)", result.Disposition, review.DispositionNeedsRevision, result.Score, designgate.DefaultThreshold)
	}
}

// ac1DesignDocument keeps every required section present. problem_analysis is
// whitespace-only, which is the single Depth finding. proposed_solution and
// implementation_plan are non-empty and lack the two subsections. Wording
// avoids SecurityHeuristicGate asset and disposition signals.
func ac1DesignDocument() map[string]interface{} {
	doc := map[string]interface{}{
		"problem_analysis":    "   ",
		"proposed_solution":   "Use a declared coverage value computed after each gate runs, and pass that value into the scorer.",
		"implementation_plan": "Add the scorer branch, then teach the pipeline to build the coverage value from gate declarations.",
		"technical_decisions": "A gate that does not declare categories leaves the run on the fully evaluated path.",
		"testing_strategy":    "Assert the score and the disposition from weights and finding costs, and fail if the finding set drifts.",
		"risk_assessment":     "A shared pipeline must not treat a missing declaration as an empty declaration.",
	}
	for _, section := range designgate.RequiredSections {
		if _, ok := doc[section]; !ok {
			// Fail closed at construction time by leaving the key absent would
			// emit CRITICAL Completeness and mask the arm. Presence is checked
			// by the finding-count guard; this branch only documents the rule.
			doc[section] = "present so the completeness finding does not fire"
		}
	}
	return doc
}

func dimensionWeights(t *testing.T, dims []review.Dimension) map[string]float64 {
	t.Helper()
	out := make(map[string]float64, len(dims))
	var sum float64
	for _, d := range dims {
		if _, dup := out[d.Name]; dup {
			t.Fatalf("duplicate dimension %q", d.Name)
		}
		out[d.Name] = d.Weight
		sum += d.Weight
	}
	if len(out) == 0 || sum == 0 {
		t.Fatalf("DesignDimensions degenerated: %d names, weight sum %v", len(out), sum)
	}
	return out
}

func formatFindings(findings []review.Finding) string {
	if len(findings) == 0 {
		return "(none)"
	}
	out := ""
	for i, f := range findings {
		if i > 0 {
			out += "; "
		}
		out += f.Severity + "/" + f.Category
	}
	return out
}

func ac1FloatsEqual(a, b float64) bool {
	const eps = 1e-9
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	return diff < eps
}
