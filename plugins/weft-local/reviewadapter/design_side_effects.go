package reviewadapter

import (
	"context"
	"fmt"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
)

// DesignReviewSideEffectsRequest supplies only recording dependencies; review owns no lifecycle writes.
type DesignReviewSideEffectsRequest struct {
	ReviewResultService *pluginservice.ReviewResultService
	Design              *model.Design
	Result              *coreresult.Result
}

// ApplyDesignReviewSideEffects records structural evidence, without changing task or design status.
func ApplyDesignReviewSideEffects(ctx context.Context, req DesignReviewSideEffectsRequest) error {
	if req.Design == nil || req.Result == nil {
		return fmt.Errorf("design snapshot and structural result are required")
	}
	if req.ReviewResultService == nil {
		return fmt.Errorf("structural review result service is required")
	}
	r, err := pluginreview.StructuralDesignReviewFromCore(req.Result)
	if err != nil {
		return err
	}
	_, err = req.ReviewResultService.RecordStructuralDesignReview(ctx, req.Design, r)
	return err
}
