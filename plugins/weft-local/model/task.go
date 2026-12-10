// Package model is the public-import re-export proxy for the weft-local
// plugin's task entity types. The actual definitions live in
// wefthq.dev/weft/plugins/weft-local/internal/model — that package
// keeps the `internal/` visibility boundary because plugin-internal
// consumers (84 files under plugins/weft-local/...) reach the types
// through their canonical home.
//
// An earlier refactor introduced this proxy package so that the now-deleted
// host internal/model bridge re-exported the canonical types without forcing
// a relocation of every plugin-internal model import. The proxy is a tiny set
// of type aliases — there is no semantic content here, just visibility
// plumbing.
//
// Why a proxy and not "move the model out of internal/":
//   - An earlier audit treated plugins/weft-local/internal/model as the
//     canonical home; relocating it would churn 84 plugin-internal imports
//     for no semantic gain.
//   - Type aliases preserve identity across the alias chain, so
//     `model.Task` (this proxy) == `internalmodel.Task` (plugin canonical)
//     at the type system level.
//   - The host bridge has been deleted; non-plugin callers now import this
//     proxy package directly. The proxy may stay (continuing to provide a
//     stable public import path) or get consolidated with the canonical
//     package via a subsequent move.

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

// ---- Task lifecycle type + status set ------------------------------------

// TaskStatus is the canonical task-lifecycle status type. Identity matches
// the internal declaration so host and plugin code share one type.
type TaskStatus = internalmodel.TaskStatus

// Lifecycle status constants under the canonical generated names. Values
// come from sdlc-contract/workflows/software-engineering.yaml via the
// generator (internal/model/task_lifecycle_generated.go).
const (
	TaskStatusTodo                   = internalmodel.TaskStatusTodo
	TaskStatusClaimed                = internalmodel.TaskStatusClaimed
	TaskStatusNeedsDesign            = internalmodel.TaskStatusNeedsDesign
	TaskStatusDesignReady            = internalmodel.TaskStatusDesignReady
	TaskStatusReadyForImplementation = internalmodel.TaskStatusReadyForImplementation
	TaskStatusInProgress             = internalmodel.TaskStatusInProgress
	TaskStatusVerified               = internalmodel.TaskStatusVerified
	TaskStatusReviewing              = internalmodel.TaskStatusReviewing
	TaskStatusWaitingForHuman        = internalmodel.TaskStatusWaitingForHuman
	TaskStatusEscalated              = internalmodel.TaskStatusEscalated
	TaskStatusBlocked                = internalmodel.TaskStatusBlocked
	TaskStatusCompleted              = internalmodel.TaskStatusCompleted
	TaskStatusCancelled              = internalmodel.TaskStatusCancelled
)

// TaskProcessName names the lifecycle process that drives Task transitions.
const TaskProcessName = internalmodel.TaskProcessName

// TaskStatuses returns the canonical lifecycle statuses in deterministic
// order as a []string slice (parity with the generator output emitted by
// every other lifecycle entity in the plugin). Re-export of the internal
// package helper so external callers can reach it without depending on
// the internal/ tree.
func TaskStatuses() []string { return internalmodel.TaskStatuses() }

// TaskStatusesTyped returns the canonical lifecycle statuses in
// deterministic order as a typed []TaskStatus slice. Re-export of the
// hand-written companion to the generated helper above, provided for callers
// that need the typed []TaskStatus form.
func TaskStatusesTyped() []TaskStatus { return internalmodel.TaskStatusesTyped() }

// IsTaskStatus reports whether value is a valid task lifecycle status.
func IsTaskStatus(value string) bool { return internalmodel.IsTaskStatus(value) }

// ---- System and work-log event constants ---------------------------------

// SystemAgentID is the agent name used for system-initiated actions.
const SystemAgentID = internalmodel.SystemAgentID

// WorkLog event type constants.
const (
	WorkLogEventClaim    = internalmodel.WorkLogEventClaim
	WorkLogEventProgress = internalmodel.WorkLogEventProgress
	WorkLogEventComplete = internalmodel.WorkLogEventComplete
	WorkLogEventRelease  = internalmodel.WorkLogEventRelease
)

// ---- Entity shapes -------------------------------------------------------

// Task represents a work item within a project, optionally linked to a release.
type Task = internalmodel.Task

// CreateTask holds the fields required to create a new task.
type CreateTask = internalmodel.CreateTask

// UpdateTaskData holds optional data fields for updating a task.
type UpdateTaskData = internalmodel.UpdateTaskData

// TaskProgress represents a progress update logged for a task.
type TaskProgress = internalmodel.TaskProgress

// TaskStatusLog represents an audit trail entry for task status changes.
type TaskStatusLog = internalmodel.TaskStatusLog

// WorkLog represents a work event logged against a task.
type WorkLog = internalmodel.WorkLog

// BatchTaskFilter specifies criteria for selecting tasks in a batch update.
type BatchTaskFilter = internalmodel.BatchTaskFilter

// BatchTaskUpdate specifies the fields to set on all matched tasks.
type BatchTaskUpdate = internalmodel.BatchTaskUpdate

// CreateTaskProgress holds the fields required to create a new progress entry.
type CreateTaskProgress = internalmodel.CreateTaskProgress

// CreateWorkLog holds the fields required to create a new work log entry.
type CreateWorkLog = internalmodel.CreateWorkLog
