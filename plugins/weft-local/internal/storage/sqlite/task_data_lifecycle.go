package sqlite

import (
	"context"
	"fmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.TaskDataLifecycleStore = (*txStore)(nil)

// UpdateTaskDataAndLifecycle merges both intents in one versioned task UPDATE.
// Only txStore exposes this primitive: transaction ownership stays with its caller.
func (t *txStore) UpdateTaskDataAndLifecycle(ctx context.Context, id string, data model.UpdateTaskData, lifecycle storage.TaskLifecycleUpdate) (*model.Task, error) {
	if data.ExpectedUpdatedAt != nil {
		return nil, fmt.Errorf("combined update forbids a data-side version: %w", model.ErrInvalid)
	}
	if lifecycle == nil || lifecycle.ExpectedUpdatedAt() == nil || lifecycle.ExpectedUpdatedAt().IsZero() {
		return nil, fmt.Errorf("combined update requires a lifecycle version: %w", model.ErrInvalid)
	}
	task, err := updateTaskRow(ctx, t.dispatchQuery(), id, data, lifecyclePatchFromStorageUpdate(lifecycle), t.WorkflowProjectRoot(), t)
	if err != nil {
		return nil, err
	}
	if lifecycle.Status() != nil {
		if err := t.closeTaskWorkSessions(ctx, id, *lifecycle.Status()); err != nil {
			return nil, err
		}
	}
	t.maybeExport("tasks", task.ID, task)
	return task, nil
}
