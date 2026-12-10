package service

import (
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// TaskDataFields contains unversioned data intent in the tasks service context. Nil pointers omit fields; empty string values clear them.
type TaskDataFields struct {
	// Title replaces the title; nil leaves it unchanged.
	Title *string
	// Description replaces the description; nil leaves it unchanged.
	Description *string
	// AcceptanceCriteria replaces acceptance criteria; nil leaves them unchanged.
	AcceptanceCriteria *string
	// Priority sets a valid priority; nil leaves it unchanged.
	Priority *string
	// AssignedTo sets the durable assignee; an empty value clears it.
	AssignedTo *string
	// LockedBy sets the data lock owner; an empty value clears it.
	LockedBy *string
	// EpicID sets the epic; an empty value clears it.
	EpicID *string
	// JourneyID sets the journey; an empty value clears it.
	JourneyID *string
	// ReleaseID sets the release; an empty value clears it.
	ReleaseID *string
	// EstimatedHours sets estimated hours; nil omits the field and zero clears it.
	EstimatedHours *float64
	WSJF           TaskWSJFEdit
}

// TaskDataUpdate updates task data under one optimistic concurrency token.
type TaskDataUpdate struct {
	ReleaseAddition taskpolicy.ReleaseAdditionApproval
	// Fields contains the unversioned data changes.
	Fields TaskDataFields
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
}

// TaskDesignClear records an explicit decision that implementation does not require a design.
type TaskDesignClear struct {
	// Actor identifies who authorized the clear; it must be nonblank.
	Actor string
	// Reason explains the clear; it must be nonblank.
	Reason string
}

// TaskTransitionCommand requests a policy-checked transition.
type TaskTransitionCommand struct {
	ReleaseClaimWaiver *ReleaseClaimWaiver
	// Status selects the target task lifecycle status.
	Status model.TaskStatus
	// Reason records why the lifecycle change was requested.
	Reason string
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
	// Force bypasses transition policy, while retaining valid statuses and storage invariants.
	Force bool
	// ChangedBy identifies the audit actor; empty selects the system actor.
	ChangedBy string
	// ClaimedBy establishes ownership on claimed or in_progress; whitespace is trimmed.
	ClaimedBy string
	// CompletedAt overrides actual completion entry; nil selects the server clock.
	CompletedAt *time.Time
	// SkipAudit suppresses status history, while retaining lifecycle field effects.
	SkipAudit bool
	// RequireAudit opts into transaction-bound policy and mandatory status history.
	RequireAudit bool

	// DesignClear authorizes an audited needs_design to todo clear; it is not design approval or an authorship waiver.
	DesignClear *TaskDesignClear
}

// TaskClearClaimCommand transitions and clears the runtime claimant and claim timestamp.
type TaskClearClaimCommand struct {
	// Status selects the target task lifecycle status.
	Status model.TaskStatus
	// Reason records why the lifecycle change was requested.
	Reason string
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
	// Force bypasses transition policy, while retaining valid statuses and storage invariants.
	Force bool
	// ChangedBy identifies the audit actor; empty selects the system actor.
	ChangedBy string
	// SkipAudit suppresses status history, while retaining lifecycle field effects.
	SkipAudit bool
	// DesignClear authorizes an audited needs_design to todo clear; it is not design approval or an authorship waiver.
	DesignClear *TaskDesignClear
}

// TaskClaimClearIntent describes a fixed-status transition that clears the runtime claim.
type TaskClaimClearIntent struct {
	// Reason records why the lifecycle change was requested.
	Reason string
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
	// Force bypasses transition policy, while retaining valid statuses and storage invariants.
	Force bool
	// ChangedBy identifies the audit actor; empty selects the system actor.
	ChangedBy string
	// SkipAudit suppresses status history, while retaining lifecycle field effects.
	SkipAudit bool
	// DesignClear authorizes an audited needs_design to todo clear; it is not design approval or an authorship waiver.
	DesignClear *TaskDesignClear
}

// TaskPauseCommand parks work and clears its runtime claim, using atomic queue storage when configured.
type TaskPauseCommand struct {
	// Reason records why the lifecycle change was requested.
	Reason string
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
	// Force bypasses transition policy, while retaining valid statuses and storage invariants.
	Force bool
	// ChangedBy identifies the audit actor; empty selects the system actor.
	ChangedBy string
	// SkipAudit suppresses status history, while retaining lifecycle field effects.
	SkipAudit bool
	// DesignClear authorizes an audited needs_design to todo clear; it is not design approval or an authorship waiver.
	DesignClear *TaskDesignClear
}

// TaskPauseEscalationCommand atomically parks work with a pending escalation.
type TaskPauseEscalationCommand struct {
	// Reason records why the lifecycle change was requested.
	Reason string
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
	// Force bypasses transition policy, while retaining valid statuses and storage invariants.
	Force bool
	// ChangedBy identifies the audit actor; empty selects the system actor.
	ChangedBy string
	// SkipAudit suppresses status history, while retaining lifecycle field effects.
	SkipAudit bool
	// DesignClear authorizes an audited needs_design to todo clear; it is not design approval or an authorship waiver.
	DesignClear *TaskDesignClear
	// Pending contains the required durable escalation intent.
	Pending *storage.PendingEscalation
}

// TaskLifecycleCommand applies raw lifecycle intent with the existing narrower transition policy.
type TaskLifecycleCommand struct {
	// Status sets a status; nil leaves it unchanged.
	Status *model.TaskStatus
	// ClaimedBy sets the runtime claimant; nil omits and an empty value clears.
	ClaimedBy *string
	// ClaimedAt omits when nil, clears when the inner pointer is nil, and otherwise sets the timestamp.
	ClaimedAt **time.Time
	// CompletedAt preserves omitted/null/value intent, subject to completion entry and exit effects.
	CompletedAt **time.Time
	// AssignedTo sets the durable assignee; nil omits and an empty value clears.
	AssignedTo *string
	// ExpectedUpdatedAt binds the write to this version; nil binds to the service snapshot.
	ExpectedUpdatedAt *time.Time
	// Reason records why the lifecycle change was requested.
	Reason string
	// Force bypasses transition policy, while retaining valid statuses and storage invariants.
	Force bool
	// ChangedBy identifies the audit actor; empty selects the system actor.
	ChangedBy string
	// SkipAudit suppresses status history, while retaining lifecycle field effects.
	SkipAudit bool
}

// TaskUpdateCommand applies data and an optional transition atomically.
type TaskUpdateCommand struct {
	ReleaseAddition    taskpolicy.ReleaseAdditionApproval
	ReleaseClaimWaiver *ReleaseClaimWaiver
	// Fields contains unversioned data intent; nil members omit fields.
	Fields TaskDataFields
	// ClearedFields records the explicit text clears already applied to Fields by the tool handler.
	ClearedFields []string
	// Status requests a transition; nil selects a data-only update.
	Status *model.TaskStatus
	// ExpectedUpdatedAt is the sole version; nil binds to the loaded snapshot.
	ExpectedUpdatedAt *time.Time
	// Force bypasses transition policy while retaining status and storage invariants.
	Force bool
	// ChangedBy identifies the ordinary audit actor; empty selects the system actor.
	ChangedBy string
	// Reason records the ordinary transition reason.
	Reason string
	// DesignClear authorizes an audited design clear, not approval or authorship handoff.
	DesignClear *TaskDesignClear
}
