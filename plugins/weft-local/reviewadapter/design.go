package reviewadapter

import (
	"context"

	coreresult "wefthq.dev/weft/core/result"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
)

// RunLocalDesignReview runs the deterministic local design-review pipeline and
// returns its neutral host envelope.
func RunLocalDesignReview(ctx context.Context, input designgate.DesignInput, search designgate.DecisionSearchFunc) (*coreresult.Result, error) {
	pipeline := designgate.NewDesignReviewPipeline("local", search)
	result, err := pipeline.Run(ctx, input)
	if err != nil {
		return nil, err
	}
	return result.ToCoreResult("local-design-review")
}

// ParseDesignSections delegates to the plugin-owned design parser.
func ParseDesignSections(content string) map[string]interface{} {
	return designgate.ParseSections(content)
}
