package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TaskDependencyService provides business logic for task dependency operations.
// It owns validation and delegates persistence to the store.
type TaskDependencyService struct {
	store storage.TaskDependencyStore
}

// NewTaskDependencyService creates a new TaskDependencyService backed by the given store.
func NewTaskDependencyService(store storage.TaskDependencyStore) *TaskDependencyService {
	return &TaskDependencyService{store: store}
}

// AddDependency validates the input and creates a new task dependency.
// Returns model.ErrInvalid if task_id or depends_on_task_id is empty,
// or if they are the same (self-dependency), or if adding the dependency
// would create a cycle.
func (s *TaskDependencyService) AddDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	if p.TaskID == "" {
		return nil, fmt.Errorf("task_id is required: %w", model.ErrInvalid)
	}
	if p.DependsOnTaskID == "" {
		return nil, fmt.Errorf("depends_on_task_id is required: %w", model.ErrInvalid)
	}
	if p.TaskID == p.DependsOnTaskID {
		return nil, fmt.Errorf("a task cannot depend on itself: %w", model.ErrInvalid)
	}

	// Check for cycles before creating.
	hasCycle, err := s.store.HasTaskDependencyCycle(ctx, p.TaskID, p.DependsOnTaskID)
	if err != nil {
		return nil, fmt.Errorf("checking for cycles: %w", err)
	}
	if hasCycle {
		return nil, fmt.Errorf("dependency %s -> %s would create a cycle: %w", p.TaskID, p.DependsOnTaskID, model.ErrInvalid)
	}

	return s.store.CreateTaskDependency(ctx, p)
}

// RemoveDependency validates the ID and deletes a task dependency.
// Returns model.ErrInvalid if id is empty.
// Returns model.ErrNotFound if no dependency exists with the given ID.
func (s *TaskDependencyService) RemoveDependency(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("id is required: %w", model.ErrInvalid)
	}
	return s.store.DeleteTaskDependency(ctx, id)
}

// ListDependencies returns task dependencies matching the given filter.
func (s *TaskDependencyService) ListDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	return s.store.ListTaskDependencies(ctx, filter)
}
