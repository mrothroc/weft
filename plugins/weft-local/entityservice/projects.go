package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// projectsAdapter wires KindProject into Provider. It translates neutral
// entity ops to *service.ProjectService calls and translates the typed
// results back to entity.Record / map[string]any.
//
// Filter field translation:
//
//   - "status" (eq) -> storage.ProjectFilter.Status
//
// Payload translation (Create):
//
//   - "name" -> model.CreateProject.Name (required)
//   - "description" -> model.CreateProject.Description
//   - "status" -> model.CreateProject.Status
//   - "priority" -> model.CreateProject.Priority
//   - "process_name" -> model.CreateProject.ProcessName
//
// Payload translation (Update):
//
//   - "name" -> *model.UpdateProject.Name
//   - "description" -> *model.UpdateProject.Description
//   - "status" -> *model.UpdateProject.Status
//   - "priority" -> *model.UpdateProject.Priority
//   - "process_name" -> *model.UpdateProject.ProcessName
//
// Projects have no lifecycle / history / batch_update operations; those
// methods return apperrors.ErrServiceUnavailable.
type projectsAdapter struct {
	svc *service.ProjectService
}

func newProjectsAdapter(svc *service.ProjectService) *kindAdapter {
	a := &projectsAdapter{svc: svc}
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

func (a *projectsAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	name, err := payloadString(op.Data, "name")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadString(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	status, err := payloadString(op.Data, "status")
	if err != nil {
		return entity.Record{}, err
	}
	priority, err := payloadString(op.Data, "priority")
	if err != nil {
		return entity.Record{}, err
	}
	processName, err := payloadString(op.Data, "process_name")
	if err != nil {
		return entity.Record{}, err
	}
	p, err := a.svc.Create(ctx, model.CreateProject{
		Name:        name,
		Description: desc,
		Status:      status,
		Priority:    priority,
		ProcessName: processName,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return projectToRecord(p), nil
}

func (a *projectsAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("project Ref.ID is required")
	}
	p, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return projectToRecord(p), nil
}

func (a *projectsAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"status": true,
	}); err != nil {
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
	filter := storage.ProjectFilter{
		Limit:  op.Page.Limit,
		Offset: offset,
	}
	// A comma-separated status value selects any of several statuses (IN);
	// a single value keeps the back-compat eq path. Empty/whitespace-only
	// entries are skipped, and an all-empty value applies no status filter.
	if statuses := splitCSV(status); len(statuses) > 1 {
		filter.Statuses = statuses
	} else if len(statuses) == 1 {
		filter.Status = statuses[0]
	}
	rows, err := a.svc.List(ctx, filter)
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, projectToRecord(&rows[i]))
	}
	return out, nil
}

func (a *projectsAdapter) update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("project Ref.ID is required")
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
	priority, err := payloadStringPtr(op.Data, "priority")
	if err != nil {
		return entity.Record{}, err
	}
	processName, err := payloadStringPtr(op.Data, "process_name")
	if err != nil {
		return entity.Record{}, err
	}
	// OCC: parse the if_match_version token and thread it through as
	// ExpectedUpdatedAt so the storage layer enforces it in the update
	// predicate (WHERE id = ? AND updated_at = ?). A nil token preserves
	// the backward-compatible current-row OCC behavior.
	expected, err := parseOCCToken(op.IfMatchVersion)
	if err != nil {
		return entity.Record{}, err
	}
	p, err := a.svc.Update(ctx, op.Ref.ID, model.UpdateProject{
		Name:              name,
		Description:       desc,
		Status:            status,
		Priority:          priority,
		ProcessName:       processName,
		ExpectedUpdatedAt: expected,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return projectToRecord(p), nil
}

func (a *projectsAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("project Ref.ID is required")
	}
	return translateError(a.svc.Delete(ctx, op.Ref.ID))
}

// projectToRecord renders a model.Project as a neutral entity.Record. The
// Data map mirrors the JSON tag names on model.Project.
func projectToRecord(p *model.Project) entity.Record {
	if p == nil {
		return entity.Record{}
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindProject, ID: p.ID},
		Lifecycle: entity.LifecycleStage(p.Status),
		Version:   occToken(p.UpdatedAt),
		CreatedAt: p.CreatedAt,
		UpdatedAt: p.UpdatedAt,
		Data: map[string]any{
			"id":           p.ID,
			"name":         p.Name,
			"description":  p.Description,
			"status":       p.Status,
			"priority":     p.Priority,
			"process_name": p.ProcessName,
			"created_at":   timeToAny(p.CreatedAt),
			"updated_at":   timeToAny(p.UpdatedAt),
		},
	}
}
