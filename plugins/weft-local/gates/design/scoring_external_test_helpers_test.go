package design_test

import (
	"context"
	design "wefthq.dev/weft/plugins/weft-local/gates/design"
	review "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// Arithmetic compatibility tests are independent of the production structural evaluator.
func newScoringTestPipeline(source string) *review.Pipeline[design.DesignInput] {
	var gates []review.Gate[design.DesignInput]
	for _, f := range design.DesignReviewGateFactories(emptyDecisionSearch) {
		gates = append(gates, f())
	}
	return review.NewPipeline(source, design.DesignDimensions, design.DefaultThreshold, gates...).WithBlockingFinding(design.IsBlockingDesignFinding)
}

func emptyDecisionSearch(context.Context, string, string, int) ([]design.DecisionSummary, error) {
	return nil, nil
}
