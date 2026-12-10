package storage

import (
	"context"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TaskDataLifecycleStore is an optional transaction-scoped task persistence port.
// Implementations merge data and lifecycle intent in one CAS, join the caller's
// transaction, and defer exports until commit. The lifecycle patch owns the sole
// required version; data.ExpectedUpdatedAt must be nil.
type TaskDataLifecycleStore interface {
	UpdateTaskDataAndLifecycle(context.Context, string, model.UpdateTaskData, TaskLifecycleUpdate) (*model.Task, error)
}
