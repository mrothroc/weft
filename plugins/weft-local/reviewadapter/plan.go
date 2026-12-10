package reviewadapter

import (
	"context"

	coreresult "wefthq.dev/weft/core/result"
	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// RunLocalPlanReview runs the deterministic local release-plan review pipeline
// and returns its neutral host envelope.
//
// An earlier change deleted the host Release alias bridge, so the
// caller-facing parameter type is the canonical plugin model.Release directly.
// The previous mechanical host-to-plugin translation step is no longer needed.
func RunLocalPlanReview(ctx context.Context, release model.Release, tasks []model.Task, depMap map[string][]string) (*coreresult.Result, error) {
	input := plangate.BuildPlanInput(release, tasks, depMap)
	pipeline := pluginreview.NewPipeline[plangate.PlanInput](
		"local",
		plangate.PlanDimensions,
		plangate.DefaultThreshold,
		plangate.NewCompletenessGate(),
		plangate.NewAdvisoriesGate(),
	)
	result, err := pipeline.Run(ctx, input)
	if err != nil {
		return nil, err
	}
	return reviewResultToCore(result, "local-plan-review")
}
