package plugin

import (
	"context"

	coreGate "wefthq.dev/weft/core/gate"
)

// ReviewCleanGateRunner is a local gate for the reviewing→completed transition.
// It passes unconditionally because the reviewing state's engine loop is
// responsible for fixing findings — this gate confirms the loop completed.
// Future versions can check that the last code review had 0 actionable findings.
type ReviewCleanGateRunner struct{}

// NewReviewCleanGateRunner creates a ReviewCleanGateRunner.
func NewReviewCleanGateRunner() *ReviewCleanGateRunner {
	return &ReviewCleanGateRunner{}
}

// RunLocal implements the LocalGateRunner contract (defined in
// internal/cli/workergates) for the review_clean gate.
func (r *ReviewCleanGateRunner) RunLocal(_ context.Context, gateName string, _ coreGate.StageOutput) (*coreGate.GateResult, error) {
	return &coreGate.GateResult{
		GateName:          gateName,
		Passed:            true,
		EvaluationSkipped: true,
	}, nil
}
