package service

import (
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type taskLifecycleUpdate struct {
	status            *model.TaskStatus
	claimedBy         *string
	claimedAt         **time.Time
	completedAt       **time.Time
	assignedTo        *string
	expectedUpdatedAt *time.Time
	audit             storage.TaskLifecycleAudit
}

func (u taskLifecycleUpdate) LifecycleAudit() storage.TaskLifecycleAudit { return u.audit }

func (u taskLifecycleUpdate) Status() *model.TaskStatus     { return u.status }
func (u taskLifecycleUpdate) ClaimedBy() *string            { return u.claimedBy }
func (u taskLifecycleUpdate) ClaimedAt() **time.Time        { return u.claimedAt }
func (u taskLifecycleUpdate) CompletedAt() **time.Time      { return u.completedAt }
func (u taskLifecycleUpdate) AssignedTo() *string           { return u.assignedTo }
func (u taskLifecycleUpdate) ExpectedUpdatedAt() *time.Time { return u.expectedUpdatedAt }

// taskLifecycleFields is raw lifecycle intent without a storage version or audit.
// The mutation request owns the version until the validated patch is built.
type taskLifecycleFields struct {
	status      *model.TaskStatus
	claimedBy   *string
	claimedAt   **time.Time
	completedAt **time.Time
	assignedTo  *string
}

// lifecycleFields translates unversioned command intent. mutateTask binds the
// validated snapshot token only when constructing the storage patch.
func (c TaskLifecycleCommand) lifecycleFields() taskLifecycleFields {
	return taskLifecycleFields{
		status: c.Status, claimedBy: c.ClaimedBy, claimedAt: c.ClaimedAt,
		completedAt: c.CompletedAt, assignedTo: c.AssignedTo,
	}
}
