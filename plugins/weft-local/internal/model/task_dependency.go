package model

import "time"

// TaskDependency represents a directed dependency edge between two tasks.
// It means TaskID depends on (is blocked by) DependsOnTaskID.
type TaskDependency struct {
	ID              string    `json:"id"`
	TaskID          string    `json:"task_id"`
	DependsOnTaskID string    `json:"depends_on_task_id"`
	CreatedAt       time.Time `json:"created_at"`
}

// CreateTaskDependency holds the fields required to create a new task dependency.
type CreateTaskDependency struct {
	TaskID          string `json:"task_id"`
	DependsOnTaskID string `json:"depends_on_task_id"`
}

// TaskDependencyFilter specifies criteria for listing task dependencies.
type TaskDependencyFilter struct {
	TaskID          string
	DependsOnTaskID string
}
