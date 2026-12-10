package model

//go:generate go run ../../../../tools/gen-lifecycle --in ../../../../sdlc-contract/workflows/software-engineering.yaml --go-out task_lifecycle_generated.go --package model --entity-title Task

import (
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// TaskStatus and the TaskStatus* constants are declared by the generator in
// task_lifecycle_generated.go (single source of truth:
// sdlc-contract/workflows/software-engineering.yaml). The hand-written
// StatusXxx aliases that once shadowed them were deleted after every call
// site migrated to the generated names; use TaskStatusTodo,
// TaskStatusInProgress, ... directly.

// SystemAgentID is the agent name used for system-initiated actions (e.g., claim timeouts).
const SystemAgentID = "system"

// WorkLogEventType constants define the event types for work log entries.
const (
	WorkLogEventClaim    = "claim"
	WorkLogEventProgress = "progress"
	WorkLogEventComplete = "complete"
	WorkLogEventRelease  = "release"
)

// Task represents a work item within a project, optionally linked to a release.
type Task struct {
	ID                 string     `json:"id"`
	ProjectID          string     `json:"project_id"`
	EpicID             string     `json:"epic_id"`    // empty string means no epic
	JourneyID          string     `json:"journey_id"` // empty string means no journey
	ReleaseID          string     `json:"release_id"` // empty string means no release
	Title              string     `json:"title"`
	Description        string     `json:"description"`
	AcceptanceCriteria string     `json:"acceptance_criteria"`
	Status             TaskStatus `json:"status"`
	Priority           string     `json:"priority"`
	AssignedTo         string     `json:"assigned_to"`
	ClaimedBy          string     `json:"claimed_by"` // agent ID who claimed the task
	ClaimedAt          *time.Time `json:"claimed_at"` // timestamp of when claimed
	// LockedBy mirrors internal/model.Task.LockedBy: the worker runtime that
	// owns completion authority for the task. Empty means unlocked. The shared
	// completion authorizer (pkg/handlers/tasks; consumed locally via
	// plugins/weft-local/internal/sharedtasks/adapter.go's localAuthorizer)
	// rejects complete calls when LockedBy is held by a different worker
	// runtime than the actor.
	LockedBy       string     `json:"locked_by"`
	EstimatedHours float64    `json:"estimated_hours"` // effort estimate in hours; zero means unset
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	CompletedAt    *time.Time `json:"completed_at"`
	// CompletedByRun is a read projection of the newest completion audit row
	// that carries a dispatched run's identity. It is populated by the tasks get
	// handler and omitted when the task was not completed by a run.
	CompletedByRun *taskaudit.RunCompletion `json:"completed_by_run,omitempty"`
	*TaskWSJF
	WSJF string `json:"wsjf,omitempty"` // derived on read
}

// CreateTask holds the fields required to create a new task.
type CreateTask struct {
	ProjectID          string    `json:"project_id"`
	EpicID             string    `json:"epic_id,omitempty"`    // optional, auto-populated from journey's epic
	JourneyID          string    `json:"journey_id,omitempty"` // optional
	ReleaseID          string    `json:"release_id,omitempty"`
	Title              string    `json:"title"`
	Description        string    `json:"description,omitempty"`
	AcceptanceCriteria string    `json:"acceptance_criteria,omitempty"`
	Status             string    `json:"status,omitempty"` // defaults to "todo" if empty
	Priority           string    `json:"priority,omitempty"`
	AssignedTo         string    `json:"assigned_to,omitempty"`
	NeedsDesign        bool      `json:"needs_design,omitempty"`
	EstimatedHours     float64   `json:"estimated_hours,omitempty"` // effort estimate in hours; zero means unset
	Score              *TaskWSJF `json:"-"`
}

// UpdateTaskData holds optional data fields for updating a task.
// A nil pointer means "don't change this field". Lifecycle columns
// (status, claimed_by, claimed_at, completed_at) are intentionally excluded
// and must be written through TaskService lifecycle methods.
type UpdateTaskData struct {
	Title              *string `json:"title,omitempty"`
	Description        *string `json:"description,omitempty"`
	AcceptanceCriteria *string `json:"acceptance_criteria,omitempty"`
	Priority           *string `json:"priority,omitempty"`
	AssignedTo         *string `json:"assigned_to,omitempty"`
	// LockedBy mirrors internal/model.UpdateTaskData.LockedBy. nil = no change;
	// empty string = clear the lock; non-empty = set the worker-runtime lock.
	LockedBy       *string  `json:"locked_by,omitempty"`
	EpicID         *string  `json:"epic_id,omitempty"`
	JourneyID      *string  `json:"journey_id,omitempty"`
	ReleaseID      *string  `json:"release_id,omitempty"`
	EstimatedHours *float64 `json:"estimated_hours,omitempty"` // nil means no change; set to 0 to clear

	// ExpectedUpdatedAt enables end-to-end optimistic concurrency control.
	// When set, the storage layer uses this value (instead of an internally
	// fetched updated_at) in the WHERE clause, ensuring the OCC check covers
	// the full read-validate-write window from the service layer.
	ExpectedUpdatedAt *time.Time `json:"-"`
	Score             **TaskWSJF `json:"-"` // nil keeps the scorecard; inner nil clears it
}

// TaskProgress represents a progress update logged for a task.
type TaskProgress struct {
	ID         string    `json:"id"`
	TaskID     string    `json:"task_id"`
	Percentage int       `json:"percentage"`
	Notes      string    `json:"notes"`
	LoggedAt   time.Time `json:"logged_at"`
}

// TaskStatusLog represents an audit trail entry for task status changes.
type TaskStatusLog struct {
	ID         string    `json:"id"`
	TaskID     string    `json:"task_id"`
	FromStatus string    `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	ChangedBy  string    `json:"changed_by"`
	ChangedAt  time.Time `json:"changed_at"`
	Reason     string    `json:"reason"`
}

// WorkLog represents a work event logged against a task.
type WorkLog struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	AgentName string    `json:"agent_name"`
	EventType string    `json:"event_type"` // claim, progress, complete, release
	Summary   string    `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
}

// BatchTaskFilter specifies criteria for selecting tasks in a batch update.
// At least one field must be non-empty (no "update all tasks" footgun).
//
// IDs is the internal "update these exact rows" handle used by the
// shared batchupdate runner for the post-status data-update step (see
// internal/service/batchupdate/batchupdate.go applyStatusAndData). When
// IDs is non-empty the storage layer scopes the UPDATE to `id IN (...)`
// and ignores the scalar filter fields, because the IDs were already
// collected under the caller's scope and the status filter would now
// be stale. Callers using the public TaskService.BatchUpdate path
// should leave IDs empty; only the runner populates it.
type BatchTaskFilter struct {
	ReleaseID string     `json:"release_id,omitempty"`
	Status    TaskStatus `json:"status,omitempty"`
	ProjectID string     `json:"project_id,omitempty"`
	IDs       []string   `json:"ids,omitempty"`
}

// BatchTaskUpdate specifies the fields to set on all matched tasks.
// At least one field must be non-nil.
//
// This struct is also reused as the body of `update_fields` in single-
// task `tasks action=update` calls (see handlers_core.go's
// registerTaskUpdateHandler). Description and AcceptanceCriteria were
// added later so single-task updates can refine an AC without forcing
// the caller through the top-level field shape.
//
// Batch-path field support (see sqlite/tasks.go batchUpdateTasks):
//   - Allowed and applied at storage: Priority, AssignedTo, ReleaseID,
//     EstimatedHours
//   - Translated to a status transition at the service layer:
//     NeedsDesign (true → status=needs_design; false → status=todo).
//     TaskService.BatchUpdate clears NeedsDesign on the storage handoff;
//     the storage layer now rejects NeedsDesign explicitly (ErrInvalid)
//     to catch any residual leak — silent drops are gone.
//   - Explicitly rejected at storage: Status (use TaskService lifecycle
//     operations so the WorkLog audit trail is preserved); NeedsDesign
//     (as noted above); Description and AcceptanceCriteria (single-task
//     update only — handleBatch in tools/tasks.go does not read them and
//     the storage layer rejects them if they ever arrive).
type BatchTaskUpdate struct {
	ReleaseID          *string     `json:"release_id,omitempty"`
	Status             *TaskStatus `json:"status,omitempty"`
	Priority           *string     `json:"priority,omitempty"`
	AssignedTo         *string     `json:"assigned_to,omitempty"`
	NeedsDesign        *bool       `json:"needs_design,omitempty"`
	EstimatedHours     *float64    `json:"estimated_hours,omitempty"`
	Description        *string     `json:"description,omitempty"`
	AcceptanceCriteria *string     `json:"acceptance_criteria,omitempty"`
}

// CreateTaskProgress holds the fields required to create a new progress entry.
type CreateTaskProgress struct {
	TaskID     string `json:"task_id"`
	Percentage int    `json:"percentage"`
	Notes      string `json:"notes"`
}

// CreateWorkLog holds the fields required to create a new work log entry.
type CreateWorkLog struct {
	TaskID    string     `json:"task_id"`
	AgentName string     `json:"agent_name"`
	EventType string     `json:"event_type"` // claim, progress, complete, release
	Summary   string     `json:"summary"`
	CreatedAt *time.Time `json:"created_at,omitempty"` // optional override; nil = server-stamp (import fidelity)
}
