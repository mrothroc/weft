package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// statusLogAdapter wires KindStatusLog into Provider. Translates neutral
// entity ops to *service.TaskService.ListStatusTransitions calls.
//
// Status log entries are APPEND-ONLY at the entity layer: they are
// written as side effects of task lifecycle transitions (Claim, Release,
// Complete, generic Transition). The neutral Create op is intentionally
// NOT supported — Capabilities.Create is false. Callers that need to
// emit a status_log entry do so by performing the corresponding task
// lifecycle transition (KindTask.Transition).
//
// Filter field translation:
//
//   - "task_id" (eq) -> storage.StatusLogFilter.TaskID
//
// Get is not currently supported by TaskService; status log entries are
// returned only via List filtered by task_id. Capabilities.Get is false.
type statusLogAdapter struct {
	svc *service.TaskService
}

func newStatusLogAdapter(svc *service.TaskService) *kindAdapter {
	a := &statusLogAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			List: true,
		},
		list: a.list,
	}
}

func (a *statusLogAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"task_id": true,
	}); err != nil {
		return nil, err
	}
	taskID, err := filterEqString(op.Filter, "task_id")
	if err != nil {
		return nil, err
	}
	offset, err := pageOffset(op.Page.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.svc.ListStatusTransitions(ctx, storage.StatusLogFilter{
		TaskID: taskID,
		Limit:  op.Page.Limit,
		Offset: offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, statusTransitionToRecord(&rows[i]))
	}
	return out, nil
}

func statusTransitionToRecord(s *model.StatusTransition) entity.Record {
	if s == nil {
		return entity.Record{}
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindStatusLog, ID: s.ID},
		Version:   occToken(s.ChangedAt),
		CreatedAt: s.ChangedAt,
		UpdatedAt: s.ChangedAt,
		Data: map[string]any{
			"id":          s.ID,
			"task_id":     s.TaskID,
			"from_status": s.FromStatus,
			"to_status":   s.ToStatus,
			"changed_by":  s.ChangedBy,
			"changed_at":  timeToAny(s.ChangedAt),
			"reason":      s.Reason,
		},
	}
}
