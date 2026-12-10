package design

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	review "wefthq.dev/weft/plugins/weft-local/internal/review"
)

type failedStructuralCheck struct{}

func (failedStructuralCheck) Name() string { return "failed-check" }
func (failedStructuralCheck) Check(context.Context, DesignInput) ([]review.Finding, error) {
	return nil, errors.New("check unavailable")
}

func TestStructuralPipelineFailsClosedOnIncompleteRun(t *testing.T) {
	for name, p := range map[string]*StructuralPipeline{"empty": NewStructuralPipeline("local"), "nil": NewStructuralPipeline("local", nil), "error": NewStructuralPipeline("local", failedStructuralCheck{})} {
		t.Run(name, func(t *testing.T) {
			r, err := p.Run(context.Background(), DesignInput{})
			if (err != nil) != (name == "error") {
				t.Fatalf("unexpected run error: %v", err)
			}
			if !r.UnableToEvaluate || r.Disposition != review.DispositionUnableToEvaluate {
				t.Fatalf("incomplete run passed: %+v", r)
			}
			cr, err := r.ToCoreResult("design_review")
			if err != nil || cr.Passed {
				t.Fatalf("incomplete run approval: %+v %v", cr, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := NewDesignReviewPipeline("local", emptyDecisionSearch).Run(ctx, DesignInput{})
	if !errors.Is(err, context.Canceled) || !r.UnableToEvaluate || len(r.ChecksRun) != 0 {
		t.Fatalf("cancelled checks reported complete: %+v %v", r, err)
	}
}

func TestStructuralPipelineCanonicalRulesWithoutScore(t *testing.T) {
	for name, content := range map[string]string{"complete": validDesignContent(), "missing": ""} {
		t.Run(name, func(t *testing.T) {
			r, err := NewDesignReviewPipeline("local", emptyDecisionSearch).Run(context.Background(), DesignInput{Document: ParseSections(content), ProjectID: "project"})
			if err != nil {
				t.Fatal(err)
			}
			want := review.StructuralPreconditionPassed
			if name == "missing" {
				want = review.DispositionNeedsRevision
			}
			if r.Disposition != want {
				t.Fatalf("disposition=%s want=%s", r.Disposition, want)
			}
			if len(r.CheckResults) != 3 || !r.CheckResults[0].Completed || !r.CheckResults[1].Completed || !r.CheckResults[2].Completed {
				t.Fatalf("checks=%+v", r.CheckResults)
			}
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err = json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if _, ok := wire["score"]; ok {
				t.Fatal("structural score present")
			}
		})
	}
}
