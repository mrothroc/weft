package review

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestAC2_RenormalizeExcludesUnevaluatedWeight proves ScoreWithCoverage
// divides by evaluated weight when a dimension is excluded, and that the
// numerator-only form is not what is returned. Dropping the division would
// score a clean judged set at its raw weight sum and pass every other
// assertion that only checks a number.
func TestAC2_RenormalizeExcludesUnevaluatedWeight(t *testing.T) {
	dims := []Dimension{
		{Name: "Judged", Weight: 0.70},
		{Name: "Reserved", Weight: 0.30},
	}
	findings := []Finding{{Category: "Judged", Severity: "MEDIUM"}}
	cov := Coverage{
		Evaluated: map[string]bool{"Judged": true},
		Reasons:   map[string]string{"Reserved": ReasonNoGateRegistered},
	}
	outcome, err := ScoreWithCoverage(findings, dims, cov)
	if err != nil {
		t.Fatalf("ScoreWithCoverage: %v", err)
	}
	if !outcome.Evaluated {
		t.Fatal("evaluated dimension was treated as inability")
	}
	if math.IsNaN(outcome.Score) || math.IsInf(outcome.Score, 0) {
		t.Fatalf("score is not a number: %v", outcome.Score)
	}

	// MEDIUM is 0.50. Numerator is 0.70*(1-0.50)=0.35. Renormalized is
	// 0.35/0.70*100 = 50. Numerator-only is 0.35*100 = 35. The two must
	// differ or this fixture is not measuring the division.
	const cost = 0.50
	numerator := 0.70 * (1.0 - cost)
	renormalized := (numerator / 0.70) * 100
	numeratorOnly := numerator * 100
	if renormalized == numeratorOnly {
		t.Fatal("AC2 fixture does not discriminate: both formulas return the same number")
	}
	if outcome.Score != renormalized {
		t.Fatalf("score = %v, want renormalized %v", outcome.Score, renormalized)
	}
	if outcome.Score == numeratorOnly {
		t.Fatalf("score = %v, which is the numerator-only form AC2 forbids", outcome.Score)
	}
	if len(outcome.Unevaluated) != 1 || outcome.Unevaluated[0].Name != "Reserved" || outcome.Unevaluated[0].Reason != ReasonNoGateRegistered {
		t.Fatalf("unevaluated = %+v, want Reserved/%s", outcome.Unevaluated, ReasonNoGateRegistered)
	}
}

// TestAC2_RenormalizeCommentSurvives reads score.go from this package's
// directory. An unreadable or empty file is a failure, not a skip: a guard
// that passes because its input vanished is the defect this release names.
func TestAC2_RenormalizeCommentSurvives(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok || file == "" {
		t.Fatal("cannot resolve this test's source path")
	}
	path := filepath.Join(filepath.Dir(file), "score.go")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		t.Fatalf("%s is empty; refusing to treat a missing comment as present", path)
	}
	src := string(body)
	for _, phrase := range []string{
		"numerator-only form",
		"a clean design whose judged dimensions sum to 0.70 would score 70",
		"Divide only when something was excluded",
	} {
		if !strings.Contains(src, phrase) {
			t.Fatalf("score.go lost the renormalization rationale %q", phrase)
		}
	}
}
