package embeddedstorage

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type releaseCodeReviewRequest struct {
	Entity string `json:"entity"`
	Body   struct {
		Evidence     releasecode.Evidence `json:"evidence"`
		Verdict      string               `json:"verdict"`
		FindingsJSON string               `json:"findings_json"`
		SourceSHA    string               `json:"source_sha"`
	} `json:"body"`
}

// Producer descriptors are trusted caller declarations, not authenticated identities.
func beginReleaseCodeReviewHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req releaseCodeReviewRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
		row, err := service.NewReleaseCodeReviewService(store).BeginReleaseCodeReview(ctx, req.Body.Evidence)
		if err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
		return json.Marshal(row)
	}
}
func completeReleaseCodeReviewHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req releaseCodeReviewRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
		row, err := service.NewReleaseCodeReviewService(store).CompleteReleaseCodeReview(ctx, req.Body.Evidence, req.Body.Verdict, req.Body.FindingsJSON, req.Body.SourceSHA)
		if err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
		return json.Marshal(row)
	}
}
