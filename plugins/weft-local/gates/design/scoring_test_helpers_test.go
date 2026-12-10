package design

import (
	"context"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// newScoringTestPipeline tests legacy arithmetic separately from production structural review.
func newScoringTestPipeline(source string) *gate.Pipeline[DesignInput] {
	var gates []gate.Gate[DesignInput]
	for _, f := range DesignReviewGateFactories(emptyDecisionSearch) {
		gates = append(gates, f())
	}
	return gate.NewPipeline(source, DesignDimensions, DefaultThreshold, gates...).WithBlockingFinding(IsBlockingDesignFinding)
}

func emptyDecisionSearch(context.Context, string, string, int) ([]DecisionSummary, error) {
	return nil, nil
}
