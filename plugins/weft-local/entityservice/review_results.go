package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// reviewResultsAdapter wires KindReviewResult into Provider. Translates
// neutral entity ops to *service.ReviewResultService calls.
//
// Review results are APPEND-ONLY in weft-local: they are written by the
// review pipeline via ReviewResultService.CacheResult (which requires a
// full ReviewResponse object) and never updated or deleted. The neutral
// Create op is intentionally NOT supported here because it cannot supply
// the pipeline-internal ReviewResponse — Capabilities.Create is false
// and the adapter returns nil for the create func. Use the pipeline's
// service-level entrypoints for review-result creation.
//
// Filter field translation:
//
//   - "task_id" (eq) -> storage.ReviewResultFilter.TaskID
//   - "review_type" (eq) -> storage.ReviewResultFilter.ReviewType
//
// Get / List / Delete / Update / BatchUpdate / Transition / History:
//
//   - Get and List are supported.
//   - Update, Delete, BatchUpdate, Transition, History are not
//     (Capabilities flags false; the adapter returns
//     apperrors.ErrServiceUnavailable defensively).
type reviewResultsAdapter struct {
	svc *service.ReviewResultService
}

func newReviewResultsAdapter(svc *service.ReviewResultService) *kindAdapter {
	a := &reviewResultsAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Get:  true,
			List: true,
		},
		get:  a.get,
		list: a.list,
	}
}

func (a *reviewResultsAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("review_result Ref.ID is required")
	}
	rr, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return reviewResultToRecord(rr), nil
}

func (a *reviewResultsAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"task_id":     true,
		"review_type": true,
	}); err != nil {
		return nil, err
	}
	taskID, err := filterEqString(op.Filter, "task_id")
	if err != nil {
		return nil, err
	}
	reviewType, err := filterEqString(op.Filter, "review_type")
	if err != nil {
		return nil, err
	}
	offset, err := pageOffset(op.Page.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.svc.List(ctx, storage.ReviewResultFilter{
		TaskID:     taskID,
		ReviewType: reviewType,
		Limit:      op.Page.Limit,
		Offset:     offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, reviewResultToRecord(&rows[i]))
	}
	return out, nil
}

func reviewResultToRecord(rr *model.ReviewResult) entity.Record {
	if rr == nil {
		return entity.Record{}
	}
	// Surface release_id / source_sha / title / content / score /
	// agent_name in Record.Data so consumers of the entity surface see
	// the same shape the host-side pluginadapter decodes off the wire
	// (see
	// internal/storage/pluginadapter/storage_adapter_review_results.go
	// decodeReviewResultWire). Previously these six fields were silently
	// stripped; readers got an audit-trail-empty Record. release_id /
	// source_sha are persisted by the local SQLite store; title /
	// content / score / agent_name are model-only fields populated at
	// the service layer (matches host local-mode behavior — see the
	// CacheResult contract).
	return entity.Record{
		Ref: entity.Ref{Kind: KindReviewResult, ID: rr.ID},
		// Review results are append-only; the OCC token is the create
		// timestamp because UpdatedAt does not exist on the model.
		Version:   occToken(rr.CreatedAt),
		CreatedAt: rr.CreatedAt,
		UpdatedAt: rr.CreatedAt,
		Data: map[string]any{
			"id":            rr.ID,
			"task_id":       rr.TaskID,
			"release_id":    rr.ReleaseID,
			"review_type":   rr.ReviewType,
			"verdict":       rr.Verdict,
			"findings_json": rr.FindingsJSON,
			"title":         rr.Title,
			"content":       rr.Content,
			"score":         rr.Score,
			"agent_name":    rr.AgentName,
			"source_sha":    rr.SourceSHA,
			"reviewed_at":   timeToAny(rr.ReviewedAt),
			"created_at":    timeToAny(rr.CreatedAt),
		},
	}
}
