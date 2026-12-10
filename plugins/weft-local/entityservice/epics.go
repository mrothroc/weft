package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// epicsAdapter wires KindEpic into Provider. Translates neutral entity
// ops to *service.EpicService calls.
//
// Filter field translation:
//
//   - "project_id" (eq) -> storage.EpicFilter.ProjectID
//   - "status" (eq) -> storage.EpicFilter.Status
//
// Payload fields recognized (Create / Update):
//
//   - "project_id" (Create only)
//   - "name"
//   - "description"
//   - "status" (Update only; Create derives status from store defaults)
//   - "priority" (int)
//   - "due_date" (RFC3339 string or time.Time)
//   - "acceptance_criteria"
type epicsAdapter struct {
	svc *service.EpicService
}

func newEpicsAdapter(svc *service.EpicService) *kindAdapter {
	a := &epicsAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create: true,
			Get:    true,
			List:   true,
			Update: true,
			Delete: true,
		},
		create: a.create,
		get:    a.get,
		list:   a.list,
		update: a.update,
		delete: a.delete,
	}
}

func (a *epicsAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	projectID, err := payloadString(op.Data, "project_id")
	if err != nil {
		return entity.Record{}, err
	}
	name, err := payloadString(op.Data, "name")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadString(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	priority, err := payloadInt(op.Data, "priority")
	if err != nil {
		return entity.Record{}, err
	}
	dueDate, err := payloadTimePtr(op.Data, "due_date")
	if err != nil {
		return entity.Record{}, err
	}
	ac, err := payloadString(op.Data, "acceptance_criteria")
	if err != nil {
		return entity.Record{}, err
	}
	e, err := a.svc.Create(ctx, model.CreateEpic{
		ProjectID:          projectID,
		Name:               name,
		Description:        desc,
		Priority:           priority,
		DueDate:            dueDate,
		AcceptanceCriteria: ac,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return epicToRecord(e), nil
}

func (a *epicsAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("epic Ref.ID is required")
	}
	e, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return epicToRecord(e), nil
}

func (a *epicsAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"project_id": true,
		"status":     true,
	}); err != nil {
		return nil, err
	}
	projectID, err := filterEqString(op.Filter, "project_id")
	if err != nil {
		return nil, err
	}
	status, err := filterEqString(op.Filter, "status")
	if err != nil {
		return nil, err
	}
	offset, err := pageOffset(op.Page.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.svc.List(ctx, storage.EpicFilter{
		ProjectID: projectID,
		Status:    status,
		Limit:     op.Page.Limit,
		Offset:    offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, epicToRecord(&rows[i]))
	}
	return out, nil
}

func (a *epicsAdapter) update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("epic Ref.ID is required")
	}
	name, err := payloadStringPtr(op.Data, "name")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadStringPtr(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	status, err := payloadStringPtr(op.Data, "status")
	if err != nil {
		return entity.Record{}, err
	}
	ac, err := payloadStringPtr(op.Data, "acceptance_criteria")
	if err != nil {
		return entity.Record{}, err
	}
	priority, err := payloadIntPtr(op.Data, "priority")
	if err != nil {
		return entity.Record{}, err
	}
	dueDatePP, err := payloadDoubleTimePtr(op.Data, "due_date")
	if err != nil {
		return entity.Record{}, err
	}
	expected, err := parseOCCToken(op.IfMatchVersion)
	if err != nil {
		return entity.Record{}, err
	}
	e, err := a.svc.Update(ctx, op.Ref.ID, model.UpdateEpic{
		Name:               name,
		Description:        desc,
		Status:             status,
		AcceptanceCriteria: ac,
		Priority:           priority,
		DueDate:            dueDatePP,
		ExpectedUpdatedAt:  expected,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return epicToRecord(e), nil
}

func (a *epicsAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("epic Ref.ID is required")
	}
	return translateError(a.svc.Delete(ctx, op.Ref.ID))
}

func epicToRecord(e *model.Epic) entity.Record {
	if e == nil {
		return entity.Record{}
	}
	data := map[string]any{
		"id":                  e.ID,
		"project_id":          e.ProjectID,
		"name":                e.Name,
		"description":         e.Description,
		"status":              e.Status,
		"priority":            e.Priority,
		"acceptance_criteria": e.AcceptanceCriteria,
		"created_at":          timeToAny(e.CreatedAt),
		"updated_at":          timeToAny(e.UpdatedAt),
	}
	if e.DueDate != nil {
		data["due_date"] = timePtrToAny(e.DueDate)
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindEpic, ID: e.ID},
		Lifecycle: entity.LifecycleStage(e.Status),
		Version:   occToken(e.UpdatedAt),
		CreatedAt: e.CreatedAt,
		UpdatedAt: e.UpdatedAt,
		Data:      data,
	}
}
