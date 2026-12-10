package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// taskDependenciesAdapter wires KindTaskDependency into Provider.
// Translates neutral entity ops to *service.TaskDependencyService calls.
//
// Task dependencies are immutable: they can be created, listed, and
// deleted, but never updated. Capabilities.Update / BatchUpdate /
// Lifecycle / History are all false.
//
// Filter field translation:
//
//   - "task_id" (eq) -> storage.TaskDependencyFilter.TaskID
//   - "depends_on_task_id" (eq) -> storage.TaskDependencyFilter.DependsOnTaskID
//
// Payload fields (Create only):
//
//   - "task_id"
//   - "depends_on_task_id"
type taskDependenciesAdapter struct {
	svc *service.TaskDependencyService
}

func newTaskDependenciesAdapter(svc *service.TaskDependencyService) *kindAdapter {
	a := &taskDependenciesAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create: true,
			List:   true,
			Delete: true,
		},
		create: a.create,
		list:   a.list,
		delete: a.delete,
	}
}

func (a *taskDependenciesAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	taskID, err := payloadString(op.Data, "task_id")
	if err != nil {
		return entity.Record{}, err
	}
	dependsOn, err := payloadString(op.Data, "depends_on_task_id")
	if err != nil {
		return entity.Record{}, err
	}
	dep, err := a.svc.AddDependency(ctx, model.CreateTaskDependency{
		TaskID:          taskID,
		DependsOnTaskID: dependsOn,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return taskDependencyToRecord(dep), nil
}

func (a *taskDependenciesAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"task_id":            true,
		"depends_on_task_id": true,
	}); err != nil {
		return nil, err
	}
	taskID, err := filterEqString(op.Filter, "task_id")
	if err != nil {
		return nil, err
	}
	dependsOn, err := filterEqString(op.Filter, "depends_on_task_id")
	if err != nil {
		return nil, err
	}
	// Pagination is unsupported: storage.TaskDependencyFilter has no
	// Limit/Offset fields. Reject non-empty cursors with ErrInvalid
	// rather than silently dropping them so callers see a deterministic
	// signal instead of a misleading partial page. Callers that need
	// to narrow results should filter by task_id / depends_on_task_id.
	if op.Page.Cursor != "" {
		return nil, errInvalidf("task_dependency: pagination cursor unsupported")
	}
	rows, err := a.svc.ListDependencies(ctx, storage.TaskDependencyFilter{
		TaskID:          taskID,
		DependsOnTaskID: dependsOn,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, taskDependencyToRecord(&rows[i]))
	}
	return out, nil
}

func (a *taskDependenciesAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("task_dependency Ref.ID is required")
	}
	return translateError(a.svc.RemoveDependency(ctx, op.Ref.ID))
}

func taskDependencyToRecord(d *model.TaskDependency) entity.Record {
	if d == nil {
		return entity.Record{}
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindTaskDependency, ID: d.ID},
		Version:   occToken(d.CreatedAt), // immutable; CreatedAt suffices as OCC token
		CreatedAt: d.CreatedAt,
		UpdatedAt: d.CreatedAt,
		Data: map[string]any{
			"id":                 d.ID,
			"task_id":            d.TaskID,
			"depends_on_task_id": d.DependsOnTaskID,
			"created_at":         timeToAny(d.CreatedAt),
		},
	}
}
