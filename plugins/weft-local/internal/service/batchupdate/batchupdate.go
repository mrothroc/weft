// Package batchupdate provides a model-neutral implementation of the
// shared BatchUpdate algorithm used by the plugin TaskService
// (plugins/weft-local/internal/service/tasks.go).
//
// # Why model-neutral
//
// The runner was originally shared by the host and plugin TaskService
// implementations, which imported different model packages. The host
// TaskService (and its tasks_batch.go entry point) was removed during an
// earlier entity-extraction refactor, so the plugin TaskService is now the sole caller. The
// package remains model-neutral by design: it speaks in neutral types
// and small interfaces, and each call site adapts its model/storage
// types in/out. The pattern mirrors plugins/weft-local/internal/taskupdate.
//
// # Algorithm
//
// Run executes the canonical BatchUpdate sequence:
//
//  1. Normalize the legacy boolean lifecycle shortcut into Status
//     (conflict with an explicit Status is rejected).
//  2. Validate the Filter has at least one field.
//  3. Validate the Update has at least one field.
//  4. Reject any unsupported fields the caller carries through
//     (e.g., plugin-only Description / AcceptanceCriteria that the
//     batch storage layer would silently drop).
//  5. Validate Priority (when present) against the priority set.
//  6. Validate Status (when present) against the StatusValidator —
//     which encapsulates the per-project process resolution that the
//     host has long supported and that the plugin now gains.
//  7. Validate EstimatedHours >= 0.
//  8. When Status is set, list matching tasks via TaskLister, enforce
//     MaxBatchSize, then validate every transition via
//     StatusValidator.CheckTransition unless Force=true.
//  9. Apply lifecycle transitions via LifecycleApplier.
//  10. When non-status data fields are present, apply them via
//     DataApplier scoped to the IDs of the rows collected in step 8
//     (NOT the caller's original filter — a status-based filter
//     becomes stale after the transition moves rows out of the
//     filtered status set). Reconcile counts: affected = max(changed,
//     storeCount). The two ops overlap on the same row set, so the
//     union of affected rows is the per-row max.
//
// All errors returned by Run carry InvalidErr in their chain when the
// failure is a caller-side validation error, so each adapter's
// errors.Is(err, model.ErrInvalid) handling remains correct.
package batchupdate

import (
	"context"
	"errors"
	"fmt"
)

// DefaultMaxBatchSize bounds the number of tasks BatchUpdate will
// validate-and-update in a single call. The cap minimizes the
// validation-to-write window (validation runs on a snapshot that could
// become stale before the apply step). Callers that need strict
// per-item OCC should use individual Update calls with retry.
const DefaultMaxBatchSize = 200

// Filter is the neutral representation of a batch filter. At least one
// field must be non-empty; an entirely empty Filter is rejected.
//
// IDs is an internal field the runner populates for the post-status
// data-update step in applyStatusAndData. It carries the IDs of the
// rows the runner already validated and transitioned, so the data
// update targets exactly those rows regardless of any status-based
// filter the caller passed in. Callers must NOT set IDs themselves —
// the runner sets it and the storage adapter honors it via the
// equivalent storage-layer Filter.IDs field. See the filter-staleness
// fix in applyStatusAndData for the bug this addresses.
//
// Limit is the optional pre-fetch cap the runner pushes down into the
// TaskLister so a broad caller-supplied filter cannot allocate a huge
// result slice before the post-fetch MaxBatchSize cap fires. Adapters
// MUST honor this by translating it into the storage-layer LIMIT
// clause when non-zero; zero means "unbounded" so existing callers that
// build Filter directly (e.g. external tests) keep their semantics. The
// runner sets Limit = MaxBatchSize + 1 on the status-change branch
// (collectAndValidateTasks) — the +1 lets the runner detect overflow
// and emit the existing 'batch too large' error.
type Filter struct {
	ProjectID string
	ReleaseID string
	Status    string
	IDs       []string
	Limit     int
}

// IsEmpty reports whether no filter field is set. IDs is intentionally
// excluded from this check — it is only populated internally by the
// runner for the post-transition data update, and an empty IDs slice
// with no other filter fields is still considered an empty
// caller-supplied filter and must be rejected.
func (f Filter) IsEmpty() bool {
	return f.ProjectID == "" && f.ReleaseID == "" && f.Status == ""
}

// Update is the neutral representation of a batch update. At least one
// of the canonical fields (Status, Priority, AssignedTo, ReleaseID,
// EstimatedHours) — or the legacy boolean lifecycle shortcut, which is
// normalized into Status — must be non-nil.
//
// UnsupportedFields lists field names the adapter knows the caller
// carried through but that the batch path does not support (e.g.,
// plugin-only Description / AcceptanceCriteria). The runner rejects
// the call with a clear error before any lifecycle mutation, so
// silent-drop bugs are impossible.
type Update struct {
	Status         *string
	Priority       *string
	AssignedTo     *string
	ReleaseID      *string
	NeedsDesign    *bool
	EstimatedHours *float64

	UnsupportedFields []string
}

// hasAnyCanonicalField reports whether any canonical (storage-supported)
// field is non-nil. NeedsDesign is treated as a Status request because
// the runner normalizes it before this check runs.
func (u Update) hasAnyCanonicalField() bool {
	return u.Status != nil ||
		u.Priority != nil ||
		u.AssignedTo != nil ||
		u.ReleaseID != nil ||
		u.EstimatedHours != nil
}

// hasNonStatusData reports whether the update has any non-status data
// fields. Used to decide whether the post-transition data-apply step
// needs to run.
func (u Update) hasNonStatusData() bool {
	return u.Priority != nil ||
		u.AssignedTo != nil ||
		u.ReleaseID != nil ||
		u.EstimatedHours != nil
}

// Task is the neutral representation of a task row consumed by the
// runner. ProjectID and Status drive per-task transition validation;
// ID drives the lifecycle apply call; UpdatedAt drives the
// expected-updated-at OCC check inside the lifecycle store.
//
// Raw is an opaque carrier for the full adapter-side task value so the
// adapter's CheckTransition path can pass it back to a host
// orchestrator whose preconditions inspect arbitrary task fields
// (e.g., ReleaseID via TransitionSubject.Raw). The runner does not
// interpret Raw; reconstructing a partial task in the adapter and
// dropping fields here would fail-open preconditions that read those
// fields. Adapters must populate Raw whenever the underlying task
// shape carries fields beyond ID/ProjectID/Status.
type Task struct {
	ID        string
	ProjectID string
	Status    string
	UpdatedAt UpdatedAtMarker
	Raw       any
}

// UpdatedAtMarker is an opaque wrapper around the lifecycle store's
// expected-updated-at value. The runner does not interpret it; it
// passes it back to LifecycleApplier when applying the patch.
type UpdatedAtMarker any

// LifecycleEffect describes the side effects a status transition has
// on lifecycle bookkeeping columns. The runner computes this from the
// old and new statuses; adapters convert it into the appropriate
// lifecycle patch shape (claim clearing, completed_at setting, etc.).
type LifecycleEffect struct {
	// EnteringCompleted is true when newStatus == completed and the
	// task was not already completed. The adapter should clear
	// claimed_by/claimed_at and set completed_at = now.
	EnteringCompleted bool
	// LeavingCompleted is true when oldStatus == completed and the
	// task is moving to a non-completed status. The adapter should
	// clear completed_at.
	LeavingCompleted bool
}

// TaskLister returns the tasks matching the filter. Used only when the
// update contains a Status change (data-only updates skip the per-task
// validation pass entirely).
type TaskLister interface {
	ListBatchTasks(ctx context.Context, filter Filter) ([]Task, error)
}

// StatusValidator validates the proposed target status and per-task
// transitions. Implementations encapsulate the per-project process
// resolution the host has long supported — when no process can be
// resolved the implementation should fall back to its static status set
// so existing semantics are preserved.
type StatusValidator interface {
	// IsValidTargetStatus reports whether the proposed status is a
	// legal target for the given filter scope. Filter.ProjectID is
	// the primary input; implementations may fall back to a static
	// set when ProjectID is empty or process resolution fails.
	IsValidTargetStatus(ctx context.Context, filter Filter, status string) bool

	// CheckTransition validates that a single task may transition to
	// the target status. Returns nil if allowed, or an InvalidErr-
	// wrapped error if not. Implementations may take advantage of
	// the shared batch context (e.g., the host caches the resolved
	// process at the start of the run to avoid an N+1 lookup).
	CheckTransition(ctx context.Context, task Task, toStatus string) error
}

// LifecycleApplier applies a single lifecycle transition. The runner
// computes the LifecycleEffect from old/new statuses; the adapter
// builds the appropriate lifecycle patch (status + expected-updated-at
// + completed_at / claim-clearing as the effect dictates). The runner
// also supplies oldStatus so the adapter can write the same lifecycle
// audit-trail entry the single-task transition path writes.
type LifecycleApplier interface {
	ApplyStatusTransition(
		ctx context.Context,
		taskID string,
		oldStatus string,
		newStatus string,
		expectedUpdatedAt UpdatedAtMarker,
		effect LifecycleEffect,
	) error
}

// BulkStatusPatch describes a single lifecycle transition inside a bulk
// apply. Each patch carries the runner-collected snapshot state needed
// to write a single row: the task ID, the new status, the OCC token
// (ExpectedUpdatedAt) captured at list time, and the LifecycleEffect
// the runner derived from (oldStatus -> newStatus).
type BulkStatusPatch struct {
	TaskID            string
	OldStatus         string
	NewStatus         string
	ExpectedUpdatedAt UpdatedAtMarker
	Effect            LifecycleEffect
}

// BulkLifecycleApplier is an optional sibling interface to
// LifecycleApplier. When the LifecycleApplier the runner is configured
// with also satisfies this interface, the runner replaces its per-task
// ApplyStatusTransition loop with a single ApplyStatusTransitionsBulk
// call. Adapters use this to collapse the N+1 storage commit pattern
// into a single transactional commit (host: SQLite WithTx; plugin
// adapter: bulk IPC envelope), preserving per-row OCC + lifecycle
// invariant validation while amortizing the commit cost.
//
// Implementations MUST preserve the per-row OCC semantics
// ApplyStatusTransition has: if any single row's OCC check fails the
// bulk call returns the same model.ErrConflict the per-task path would.
// Partial-application is permitted (e.g. SQLite WithTx rolls back on
// error; an HTTP/IPC bulk endpoint may apply some rows before failing).
// On error the runner reports the partial count via the changed counter
// so callers see exactly how many transitions committed.
type BulkLifecycleApplier interface {
	ApplyStatusTransitionsBulk(ctx context.Context, patches []BulkStatusPatch) error
}

// DataApplier applies the non-status data fields to all rows matching
// the filter and returns the number of rows the storage layer touched.
type DataApplier interface {
	ApplyDataUpdate(ctx context.Context, filter Filter, update Update) (int, error)
}

// PriorityValidator reports whether a non-empty priority string is one
// of the accepted values. Implementations typically return
// {critical, high, medium, low}.
type PriorityValidator interface {
	IsValidPriority(p string) bool
}

// PriorityValidatorFunc is a function adapter for PriorityValidator.
type PriorityValidatorFunc func(string) bool

// IsValidPriority implements PriorityValidator.
func (f PriorityValidatorFunc) IsValidPriority(p string) bool { return f(p) }

// Deps bundles the runner's required collaborators. Each adapter
// constructs a Deps value at the start of its BatchUpdate method,
// then calls Run.
type Deps struct {
	Lister            TaskLister
	StatusValidator   StatusValidator
	LifecycleApplier  LifecycleApplier
	DataApplier       DataApplier
	AdmitDataUpdate   func(context.Context, Filter, Update) error
	PriorityValidator PriorityValidator

	// InvalidErr is the model.ErrInvalid sentinel for this call
	// site. Validation errors are wrapped with this sentinel so
	// adapter-level errors.Is checks continue to work.
	InvalidErr error

	// MaxBatchSize caps the number of tasks the runner will validate
	// in one call. Zero means DefaultMaxBatchSize.
	MaxBatchSize int

	// TodoStatus / NeedsDesignStatus / CompletedStatus let the runner stay
	// model-neutral while still handling legacy shortcut normalization and the
	// entering/leaving-completed lifecycle effect.
	TodoStatus        string
	NeedsDesignStatus string
	CompletedStatus   string
}

// Run executes the canonical BatchUpdate algorithm. See package
// documentation for the step-by-step flow.
//
// Returned counts:
//   - When Status is set, returned count is max(statusTransitions,
//     dataRowsUpdated). The two ops act on the same row set (the
//     post-validation snapshot — the data update is routed by IDs to
//     the rows the runner already collected), so the union of
//     affected rows is the per-row max.
//   - When Status is not set, returned count is exactly the storage
//     data-update row count.
func Run(ctx context.Context, deps Deps, filter Filter, update Update, force bool) (int, error) {
	if deps.InvalidErr == nil {
		return 0, errors.New("batchupdate.Run: Deps.InvalidErr is required")
	}
	if deps.MaxBatchSize <= 0 {
		deps.MaxBatchSize = DefaultMaxBatchSize
	}

	if err := normalizeNeedsDesign(&update, deps.TodoStatus, deps.NeedsDesignStatus, deps.InvalidErr); err != nil {
		return 0, err
	}

	if filter.IsEmpty() {
		return 0, fmt.Errorf("batch filter must have at least one field: %w", deps.InvalidErr)
	}
	if !update.hasAnyCanonicalField() {
		return 0, fmt.Errorf("batch update must have at least one field: %w", deps.InvalidErr)
	}
	if len(update.UnsupportedFields) > 0 {
		return 0, fmt.Errorf("batch update does not support fields %v (use single-task update): %w",
			update.UnsupportedFields, deps.InvalidErr)
	}

	if err := validateUpdateValues(ctx, deps, filter, update); err != nil {
		return 0, err
	}

	if update.Status == nil {
		// Pure data update. Defensive clear of NeedsDesign — it has
		// already been normalized into Status (which is nil here)
		// above; this guard prevents a future regression from leaking
		// the residual flag into a DataApplier that may reject it.
		update.NeedsDesign = nil
		if deps.AdmitDataUpdate != nil {
			if err := deps.AdmitDataUpdate(ctx, filter, update); err != nil {
				return 0, err
			}
		}
		return deps.DataApplier.ApplyDataUpdate(ctx, filter, update)
	}

	matchingTasks, err := collectAndValidateTasks(ctx, deps, filter, *update.Status, force)
	if err != nil {
		return 0, err
	}
	return applyStatusAndData(ctx, deps, update, matchingTasks)
}

func normalizeNeedsDesign(update *Update, todoStatus, needsDesignStatus string, invalidErr error) error {
	if update.NeedsDesign == nil {
		return nil
	}
	target := todoStatus
	if *update.NeedsDesign {
		target = needsDesignStatus
	}
	if update.Status != nil && *update.Status != target {
		return fmt.Errorf("status %q conflicts with lifecycle shortcut=%v (target status %q): %w",
			*update.Status, *update.NeedsDesign, target, invalidErr)
	}
	update.Status = &target
	return nil
}

func validateUpdateValues(ctx context.Context, deps Deps, filter Filter, update Update) error {
	if update.Status != nil {
		if !deps.StatusValidator.IsValidTargetStatus(ctx, filter, *update.Status) {
			return fmt.Errorf("invalid status %q: %w", *update.Status, deps.InvalidErr)
		}
	}
	if update.Priority != nil {
		if deps.PriorityValidator == nil || !deps.PriorityValidator.IsValidPriority(*update.Priority) {
			return fmt.Errorf("invalid priority %q (must be \"critical\", \"high\", \"medium\", or \"low\"): %w",
				*update.Priority, deps.InvalidErr)
		}
	}
	if update.EstimatedHours != nil && *update.EstimatedHours < 0 {
		return fmt.Errorf("estimated_hours must be >= 0: %w", deps.InvalidErr)
	}
	return nil
}

func collectAndValidateTasks(ctx context.Context, deps Deps, filter Filter, newStatus string, force bool) ([]Task, error) {
	// Defense-in-depth: push MaxBatchSize+1 into the lister so a broad
	// filter cannot allocate a huge result slice in storage before the
	// post-fetch cap check rejects the call. Adapters that honor Limit
	// translate it into the storage-layer LIMIT clause. Adapters that
	// ignore Limit (legacy) still work — the post-fetch cap below catches
	// the overflow either way; the limit just keeps the pre-cap allocation
	// bounded.
	scopedFilter := filter
	scopedFilter.Limit = deps.MaxBatchSize + 1
	tasks, err := deps.Lister.ListBatchTasks(ctx, scopedFilter)
	if err != nil {
		return nil, fmt.Errorf("listing tasks for batch validation: %w", err)
	}
	if len(tasks) > deps.MaxBatchSize {
		return nil, fmt.Errorf("batch too large (%d tasks, max %d): %w",
			len(tasks), deps.MaxBatchSize, deps.InvalidErr)
	}
	if !force {
		for _, task := range tasks {
			if task.Status == newStatus {
				continue
			}
			if err := deps.StatusValidator.CheckTransition(ctx, task, newStatus); err != nil {
				return nil, fmt.Errorf("task %s: %w", task.ID, err)
			}
		}
	}
	return tasks, nil
}

// applyLifecycleTransitions writes the new status to every row in
// matchingTasks whose current status differs, computing the
// LifecycleEffect per row. When the LifecycleApplier also satisfies
// BulkLifecycleApplier the runner collapses the writes into a single
// ApplyStatusTransitionsBulk call; otherwise it falls back to the
// per-task ApplyStatusTransition loop. The returned count is the number
// of rows that actually transitioned (no-op rows where current ==
// target are skipped in both paths). On bulk failure the runner cannot
// know which subset committed — the BulkLifecycleApplier contract
// requires the implementation to report partial success only via the
// transaction model (e.g. SQLite WithTx rolls back the whole batch),
// so the runner reports `changed = 0` on bulk error to avoid lying
// about partial success.
func applyLifecycleTransitions(ctx context.Context, deps Deps, newStatus string, matchingTasks []Task) (int, error) {
	if bulk, ok := deps.LifecycleApplier.(BulkLifecycleApplier); ok {
		patches := make([]BulkStatusPatch, 0, len(matchingTasks))
		for _, task := range matchingTasks {
			if task.Status == newStatus {
				continue
			}
			patches = append(patches, BulkStatusPatch{
				TaskID:            task.ID,
				OldStatus:         task.Status,
				NewStatus:         newStatus,
				ExpectedUpdatedAt: task.UpdatedAt,
				Effect: LifecycleEffect{
					EnteringCompleted: newStatus == deps.CompletedStatus && task.Status != deps.CompletedStatus,
					LeavingCompleted:  task.Status == deps.CompletedStatus && newStatus != deps.CompletedStatus,
				},
			})
		}
		if len(patches) == 0 {
			return 0, nil
		}
		if err := bulk.ApplyStatusTransitionsBulk(ctx, patches); err != nil {
			return 0, fmt.Errorf("bulk lifecycle transition (%d patches): %w", len(patches), err)
		}
		return len(patches), nil
	}
	changed := 0
	for _, task := range matchingTasks {
		if task.Status == newStatus {
			continue
		}
		effect := LifecycleEffect{
			EnteringCompleted: newStatus == deps.CompletedStatus && task.Status != deps.CompletedStatus,
			LeavingCompleted:  task.Status == deps.CompletedStatus && newStatus != deps.CompletedStatus,
		}
		if err := deps.LifecycleApplier.ApplyStatusTransition(ctx, task.ID, task.Status, newStatus, task.UpdatedAt, effect); err != nil {
			return changed, fmt.Errorf("updating task %s lifecycle: %w", task.ID, err)
		}
		changed++
	}
	return changed, nil
}

func applyStatusAndData(ctx context.Context, deps Deps, update Update, matchingTasks []Task) (int, error) {
	if !update.hasNonStatusData() || len(matchingTasks) == 0 {
		return applyLifecycleTransitions(ctx, deps, *update.Status, matchingTasks)
	}
	dataUpdate := update
	dataUpdate.Status = nil
	// NeedsDesign has been translated into Status above and applied
	// via lifecycle transitions; the storage layer rejects
	// NeedsDesign on its own (mirroring Status). Clear the residual
	// flag so the copy does not trip the storage rejection.
	dataUpdate.NeedsDesign = nil
	// Scope the data update to the IDs we just collected and (possibly)
	// transitioned, NOT to the caller's original filter. A status-based
	// filter (e.g. status=todo with target status=blocked) would re-match
	// zero rows after the transition because every row has moved out of
	// the filter set, silently dropping the data fields on the transitioned
	// subset. The captured IDs are the authoritative target row set for the
	// data update — they include both transitioned rows and status-no-op
	// rows (rows already at the target status whose data fields still need
	// updating). We deliberately strip ProjectID/ReleaseID/Status from the
	// data filter so the storage layer's WHERE clause is exactly
	// `id IN (?, ?, ...)`; the listing step already enforced any
	// caller-supplied scope before we collected the IDs.
	dataFilter := Filter{IDs: make([]string, 0, len(matchingTasks))}
	for _, task := range matchingTasks {
		dataFilter.IDs = append(dataFilter.IDs, task.ID)
	}
	if deps.AdmitDataUpdate != nil {
		if err := deps.AdmitDataUpdate(ctx, dataFilter, dataUpdate); err != nil {
			return 0, err
		}
	}
	changed, err := applyLifecycleTransitions(ctx, deps, *update.Status, matchingTasks)
	if err != nil {
		return changed, err
	}
	storeCount, err := deps.DataApplier.ApplyDataUpdate(ctx, dataFilter, dataUpdate)
	if err != nil {
		return changed, err
	}
	// Reconcile the two affected counts. `changed` is the number of
	// status transitions; `storeCount` is the number of rows the storage
	// layer touched with the data-field update. The data update is routed
	// by the captured row IDs (see dataFilter above), so the two ops act
	// on the same row set — the post-validation snapshot. The union of
	// affected rows is max(changed, storeCount). Using only `changed`
	// would under-report when some rows were status no-ops but still
	// received the data update.
	return max(changed, storeCount), nil
}
