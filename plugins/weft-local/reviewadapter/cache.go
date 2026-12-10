package reviewadapter

import (
	"context"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
)

// ReviewResponseFromResult converts a plugin-owned review result to the
// plugin-owned MCP/cache response shape.
func ReviewResponseFromResult(result *pluginreview.ReviewResult) *ReviewResponse {
	if result == nil {
		return &ReviewResponse{}
	}
	findings := make([]pluginreview.Finding, len(result.Findings))
	copy(findings, result.Findings)
	var status string
	switch result.Disposition {
	case pluginreview.DispositionApproved:
		status = model.ReviewVerdictApproved
	case pluginreview.DispositionNeedsRevision:
		status = model.ReviewVerdictNeedsRevision
	default:
		status = result.Disposition
	}
	return &ReviewResponse{
		Status:   status,
		Findings: pluginreview.WithFindingRecommendations(findings),
	}
}

// ReviewCacheEnvelope normalizes a plugin-owned response into the review cache
// envelope. The findings are copied so the cached envelope is independent of
// the caller's slice.
func ReviewCacheEnvelope(resp *ReviewResponse) *pluginservice.ReviewCacheEnvelope {
	if resp == nil {
		return nil
	}
	out := &pluginservice.ReviewCacheEnvelope{Status: resp.Status}
	if len(resp.Findings) > 0 {
		out.Findings = make([]pluginreview.Finding, len(resp.Findings))
		copy(out.Findings, resp.Findings)
	}
	return out
}

// CacheCodeReviewResult stores a code-review result using the neutral host
// cache service while keeping rich review decoding inside weft-local.
func CacheCodeReviewResult(ctx context.Context, svc *pluginservice.ReviewResultService, agentName, taskID, releaseID string, cr *coreresult.Result) error {
	if cr == nil || svc == nil {
		return nil
	}
	rr, err := reviewResultFromCore(cr)
	if err != nil {
		return err
	}
	resp := ReviewResponseFromResult(rr)

	opts := []pluginservice.ReviewResultCacheOption{
		pluginservice.WithReviewResultReleaseID(releaseID),
		pluginservice.WithReviewResultScore(rr.Score),
	}
	if rr.SourceSHA != "" {
		opts = append(opts, pluginservice.WithReviewResultSourceSHA(rr.SourceSHA))
	}

	_, err = svc.CacheResult(ctx, taskID, model.ReviewTypeCode, agentName, ReviewCacheEnvelope(resp), opts...)
	return err
}
