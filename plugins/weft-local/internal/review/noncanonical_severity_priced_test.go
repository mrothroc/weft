package review

import "testing"

// TestNonCanonicalSeverityIsPriced is deliberately minimal and uses ONLY the
// stable API (ScoreWithCoverage and Score), so it compiles against both the
// pre-fix and the fixed tree. It is the behavioural test the AC3 mutation proof
// relies on: a non-canonical "high" must score the same as a canonical "HIGH"
// and strictly lower than no finding at all.
func TestNonCanonicalSeverityIsPriced(t *testing.T) {
	dims := []Dimension{{Name: "Quality", Weight: 1.0}}
	cov := Coverage{Evaluated: map[string]bool{"Quality": true}}

	clean, err := ScoreWithCoverage(nil, dims, cov)
	if err != nil {
		t.Fatalf("clean: unexpected error: %v", err)
	}
	canonical, err := ScoreWithCoverage([]Finding{{Severity: "HIGH", Category: "Quality"}}, dims, cov)
	if err != nil {
		t.Fatalf("canonical: unexpected error: %v", err)
	}
	nonCanonical, err := ScoreWithCoverage([]Finding{{Severity: "high", Category: "Quality"}}, dims, cov)
	if err != nil {
		t.Fatalf("non-canonical: unexpected error: %v", err)
	}

	if nonCanonical.Score != canonical.Score {
		t.Errorf("score(\"high\") = %v, want %v (\"high\" must equal \"HIGH\")", nonCanonical.Score, canonical.Score)
	}
	if nonCanonical.Score >= clean.Score {
		t.Errorf("score(\"high\") = %v, want < clean score %v (a non-canonical miss must not cost zero)", nonCanonical.Score, clean.Score)
	}
}
