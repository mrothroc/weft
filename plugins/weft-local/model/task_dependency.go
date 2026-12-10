// Package model — task-dependency types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TaskDependency represents a directed dependency edge between two tasks.
// It means TaskID depends on (is blocked by) DependsOnTaskID.
type TaskDependency = internalmodel.TaskDependency

// CreateTaskDependency holds the fields required to create a new task
// dependency.
type CreateTaskDependency = internalmodel.CreateTaskDependency

// TaskDependencyFilter specifies criteria for listing task dependencies.
type TaskDependencyFilter = internalmodel.TaskDependencyFilter
