package dispatch

import (
	"context"
	"time"
)

// QueueAdmin manages the selected provider queue (list, cancel, requeue).
type QueueAdmin interface {
	ListQueuedTasks(ctx context.Context) ([]QueuedTaskInfo, error)
	CancelTask(ctx context.Context, taskID string) error
	RequeueTask(ctx context.Context, taskID string) error
}

// QueuedTaskInfo describes opaque input waiting in the selected provider queue.
type QueuedTaskInfo struct {
	TaskID         string            `json:"task_id"`
	RequiredEngine string            `json:"required_engine,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	EnqueuedAt     time.Time         `json:"enqueued_at"`
	HasWorkflow    bool              `json:"has_workflow,omitempty"`
}
