package model

import (
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// StatusTransition records a single status change for a task.
// These records form an immutable audit log of task lifecycle events.
type StatusTransition struct {
	ID          string                 `json:"id"`
	TaskID      string                 `json:"task_id"`
	FromStatus  string                 `json:"from_status"`
	ToStatus    string                 `json:"to_status"`
	ChangedBy   string                 `json:"changed_by"`
	ChangedAt   time.Time              `json:"changed_at"`
	Reason      string                 `json:"reason"`
	ActionAudit *taskaudit.ActionAudit `json:"action_audit,omitempty"`
}

// CreateStatusTransition holds the fields required to create a new status
// transition record. The ID and ChangedAt are generated automatically.
type CreateStatusTransition struct {
	TaskID     string `json:"task_id"`
	FromStatus string `json:"from_status"`
	ToStatus   string `json:"to_status"`
	ChangedBy  string `json:"changed_by"`
	Reason     string `json:"reason"`
}
