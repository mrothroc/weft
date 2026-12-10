package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// journeysAdapter wires KindJourney into Provider. Translates neutral
// entity ops to *service.JourneyService calls.
//
// Filter field translation:
//
//   - "epic_id" (eq) -> storage.JourneyFilter.EpicID
//   - "status" (eq) -> storage.JourneyFilter.Status
//
// Payload fields:
//
//   - "epic_id" (Create + Update)
//   - "name"
//   - "description"
//   - "status" (Update only)
//   - "priority" (int)
//   - "due_date"
type journeysAdapter struct {
	svc *service.JourneyService
}

func newJourneysAdapter(svc *service.JourneyService) *kindAdapter {
	a := &journeysAdapter{svc: svc}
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

func (a *journeysAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	epicID, err := payloadString(op.Data, "epic_id")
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
	j, err := a.svc.Create(ctx, model.CreateJourney{
		EpicID:      epicID,
		Name:        name,
		Description: desc,
		Priority:    priority,
		DueDate:     dueDate,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return journeyToRecord(j), nil
}

func (a *journeysAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("journey Ref.ID is required")
	}
	j, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return journeyToRecord(j), nil
}

func (a *journeysAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"epic_id": true,
		"status":  true,
	}); err != nil {
		return nil, err
	}
	epicID, err := filterEqString(op.Filter, "epic_id")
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
	rows, err := a.svc.List(ctx, storage.JourneyFilter{
		EpicID: epicID,
		Status: status,
		Limit:  op.Page.Limit,
		Offset: offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, journeyToRecord(&rows[i]))
	}
	return out, nil
}

func (a *journeysAdapter) update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("journey Ref.ID is required")
	}
	epicID, err := payloadStringPtr(op.Data, "epic_id")
	if err != nil {
		return entity.Record{}, err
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
	j, err := a.svc.Update(ctx, op.Ref.ID, model.UpdateJourney{
		EpicID:            epicID,
		Name:              name,
		Description:       desc,
		Status:            status,
		Priority:          priority,
		DueDate:           dueDatePP,
		ExpectedUpdatedAt: expected,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return journeyToRecord(j), nil
}

func (a *journeysAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("journey Ref.ID is required")
	}
	return translateError(a.svc.Delete(ctx, op.Ref.ID))
}

func journeyToRecord(j *model.Journey) entity.Record {
	if j == nil {
		return entity.Record{}
	}
	data := map[string]any{
		"id":          j.ID,
		"epic_id":     j.EpicID,
		"name":        j.Name,
		"description": j.Description,
		"status":      j.Status,
		"priority":    j.Priority,
		"created_at":  timeToAny(j.CreatedAt),
		"updated_at":  timeToAny(j.UpdatedAt),
	}
	if j.DueDate != nil {
		data["due_date"] = timePtrToAny(j.DueDate)
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindJourney, ID: j.ID},
		Lifecycle: entity.LifecycleStage(j.Status),
		Version:   occToken(j.UpdatedAt),
		CreatedAt: j.CreatedAt,
		UpdatedAt: j.UpdatedAt,
		Data:      data,
	}
}
