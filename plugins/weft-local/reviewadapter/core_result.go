package reviewadapter

import (
	"errors"
	"fmt"

	coreresult "wefthq.dev/weft/core/result"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// ErrDecodeCoreResult wraps failures to recover the local review DTO from a
// neutral core/result envelope.
var ErrDecodeCoreResult = errors.New("decode local review result")

func reviewResultToCore(rr *pluginreview.ReviewResult, gateName string) (*coreresult.Result, error) {
	if rr == nil {
		return nil, nil
	}
	cr, err := pluginreview.ToCoreResult(*rr, gateName)
	if err != nil {
		return nil, fmt.Errorf("converting review result to core envelope: %w", err)
	}
	return &cr, nil
}

func reviewResultFromCore(cr *coreresult.Result) (*pluginreview.ReviewResult, error) {
	if cr == nil {
		return nil, nil
	}
	rr, err := pluginreview.FromCoreResult(*cr)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecodeCoreResult, err)
	}
	return &rr, nil
}
