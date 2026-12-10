package review

import (
	"context"
	"errors"
	"math"
	"testing"
)

// emptyDeclarer implements CategoryDeclarer but declares no dimension name.
// It is the degenerate declarer for AC9 arm 1.
type emptyDeclarer struct{}

func (emptyDeclarer) Name() string { return "empty-declarer" }
func (emptyDeclarer) Check(context.Context, string) ([]Finding, error) {
	return nil, nil
}
func (emptyDeclarer) DeclaredCategories() []string { return nil }
func (emptyDeclarer) ReasonFor(string) string      { return "" }

// TestAC9_UnableToEvaluateArm drives a pipeline whose only declarer declares
// nothing. Every dimension is unevaluated, so the run is inability, not a
// scored verdict. Assert the sentinel and the constant, never a threshold.
func TestAC9_UnableToEvaluateArm(t *testing.T) {
	dims := []Dimension{{Name: "A", Weight: 0.5}, {Name: "B", Weight: 0.5}}

	// The sentinel and ScoreOutcome come from ScoreWithCoverage directly.
	outcome, err := ScoreWithCoverage(nil, dims, Coverage{Evaluated: map[string]bool{}})
	if !errors.Is(err, ErrUnableToEvaluate) {
		t.Fatalf("err = %v, want ErrUnableToEvaluate", err)
	}
	if outcome.Evaluated != false {
		t.Fatalf("Evaluated = %v, want false", outcome.Evaluated)
	}

	// The ReviewResult fields come from the pipeline, whose only declarer
	// declares nothing. Pipeline.Run returns firstErr (nil here); the
	// inability is carried on the result, not the error.
	p := NewPipeline("local", dims, 70, emptyDeclarer{})
	result, runErr := p.Run(context.Background(), "x")
	if runErr != nil {
		t.Fatalf("Run: %v", runErr)
	}
	if result.UnableToEvaluate != true {
		t.Fatalf("UnableToEvaluate = %v, want true", result.UnableToEvaluate)
	}
	if result.Disposition != DispositionUnableToEvaluate {
		t.Fatalf("Disposition = %q, want %q", result.Disposition, DispositionUnableToEvaluate)
	}
	if result.Score != 0 {
		t.Fatalf("Score = %v, want 0", result.Score)
	}
	if math.IsNaN(result.Score) || math.IsInf(result.Score, 0) {
		t.Fatalf("Score is not a number: %v", result.Score)
	}
}

// TestAC9_ScoredZeroArm proves a scored 0 is distinguishable from inability.
// One evaluated dimension at penalty 1.0 yields Score 0, UnableToEvaluate
// false, and NEEDS_REVISION — a caller reading only the float cannot confuse
// the two.
func TestAC9_ScoredZeroArm(t *testing.T) {
	dims := []Dimension{{Name: "A", Weight: 1.0}}
	findings := []Finding{{Category: "A", Severity: "CRITICAL"}}
	outcome, err := ScoreWithCoverage(findings, dims, Coverage{
		Evaluated: map[string]bool{"A": true},
	})
	if err != nil {
		t.Fatalf("ScoreWithCoverage: %v", err)
	}
	if outcome.Score != 0 {
		t.Fatalf("Score = %v, want 0", outcome.Score)
	}
	if outcome.Evaluated != true {
		t.Fatalf("Evaluated = %v, want true", outcome.Evaluated)
	}
	if math.IsNaN(outcome.Score) || math.IsInf(outcome.Score, 0) {
		t.Fatalf("Score is not a number: %v", outcome.Score)
	}

	policy := ScoringPolicyFromDimensions(dims, 70)
	if got := DeriveDispositionWithPolicy(outcome.Score, policy); got != DispositionNeedsRevision {
		t.Fatalf("disposition = %q, want %q", got, DispositionNeedsRevision)
	}
}

// TestAC9_NoNaNOrInfOverTable asserts every score the table produces is a
// finite number.
func TestAC9_NoNaNOrInfOverTable(t *testing.T) {
	table := []struct {
		name     string
		findings []Finding
		dims     []Dimension
		cov      Coverage
		wantEval bool
		wantErr  bool
	}{
		{"full", nil, []Dimension{{Name: "A", Weight: 1.0}}, Coverage{Evaluated: map[string]bool{"A": true}}, true, false},
		{"excluded", nil, []Dimension{{Name: "A", Weight: 0.5}, {Name: "B", Weight: 0.5}}, Coverage{Evaluated: map[string]bool{"A": true}, Reasons: map[string]string{"B": ReasonNoGateRegistered}}, true, false},
		{"none", nil, []Dimension{{Name: "A", Weight: 1.0}}, Coverage{Evaluated: map[string]bool{}}, false, true},
	}
	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			outcome, err := ScoreWithCoverage(tt.findings, tt.dims, tt.cov)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if outcome.Evaluated != tt.wantEval {
				t.Fatalf("Evaluated = %v, want %v", outcome.Evaluated, tt.wantEval)
			}
			if math.IsNaN(outcome.Score) || math.IsInf(outcome.Score, 0) {
				t.Fatalf("Score is not a number: %v", outcome.Score)
			}
		})
	}
}
