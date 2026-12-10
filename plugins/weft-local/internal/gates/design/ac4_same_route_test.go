package design

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// TestAC4_SameRouteDifferentReasons proves Constraint Coverage is excluded by
// ONE mechanism: the score depends only on which dimension is absent from
// Coverage.Evaluated, never on the reason string. The two reasons are produced
// by two different sources — the constant, and a real KBConstraintGate with a
// successful empty search through its declarer — and must yield the same number.
func TestAC4_SameRouteDifferentReasons(t *testing.T) {
	const constraintCoverage = "Constraint Coverage"

	// One MEDIUM finding in a judged dimension, so the score is not 100 and
	// the exclusion of Constraint Coverage actually moves the number.
	findings := []gate.Finding{{Category: "Completeness", Severity: "MEDIUM"}}

	// Full coverage except Constraint Coverage.
	evaluated := map[string]bool{}
	for _, d := range DesignDimensions {
		evaluated[d.Name] = true
	}
	delete(evaluated, constraintCoverage)

	// (a) reason from the constant.
	scoreA, err := gate.ScoreWithCoverage(findings, DesignDimensions, gate.Coverage{
		Evaluated: evaluated,
		Reasons:   map[string]string{constraintCoverage: gate.ReasonNoGateRegistered},
	})
	if err != nil {
		t.Fatalf("ScoreWithCoverage (a): %v", err)
	}

	// (b) reason produced by a real KBConstraintGate with a successful empty search,
	// through its declarer (ReasonFor), not a hand-written string.
	search := &capturingSearch{}
	kb := NewKBConstraintGate(search.fn())
	if _, err := kb.Check(context.Background(), DesignInput{Document: map[string]interface{}{"problem_analysis": "ledger"}, TaskID: "ac4", ProjectID: "project"}); err != nil {
		t.Fatalf("KBConstraintGate.Check: %v", err)
	}
	reasonB := kb.ReasonFor(constraintCoverage)
	if reasonB != gate.ReasonNoKBDecisionsFound {
		t.Fatalf("KBConstraintGate.ReasonFor(%q) = %q, want %q", constraintCoverage, reasonB, gate.ReasonNoKBDecisionsFound)
	}
	scoreB, err := gate.ScoreWithCoverage(findings, DesignDimensions, gate.Coverage{
		Evaluated: evaluated,
		Reasons:   map[string]string{constraintCoverage: reasonB},
	})
	if err != nil {
		t.Fatalf("ScoreWithCoverage (b): %v", err)
	}

	if scoreA.Score != scoreB.Score {
		t.Fatalf("same excluded dimension scored differently: (a)=%v (b)=%v", scoreA.Score, scoreB.Score)
	}
	if gate.ReasonNoGateRegistered == gate.ReasonNoKBDecisionsFound {
		t.Fatal("the two reasons are identical; the fixture cannot prove they differ")
	}
}

// TestAC4_ScorerHasNoConstraintCoverageSpecialCase reads score.go and asserts
// it contains no "Constraint Coverage" literal. A per-dimension special case
// would be a second mechanism; its absence is what proves one route.
func TestAC4_ScorerHasNoConstraintCoverageSpecialCase(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok || file == "" {
		t.Fatal("cannot resolve this test's source path")
	}
	path := filepath.Join(filepath.Dir(file), "..", "..", "review", "score.go")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		t.Fatalf("%s is empty; refusing to treat a missing literal as absent", path)
	}
	if strings.Contains(string(body), "Constraint Coverage") {
		t.Fatal("score.go contains a \"Constraint Coverage\" literal; the scorer has a per-dimension special case")
	}
}
