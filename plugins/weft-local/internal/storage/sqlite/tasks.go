package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// createTask inserts a new task and returns the created entity.
// Timestamps are generated in Go for consistency across storage backends.
// Returns model.ErrNotFound if project_id or release_id references a non-existent entity.
func createTask(ctx context.Context, q querier, p model.CreateTask, historical *time.Time) (*model.Task, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating task: %w", err)
	}
	now := formatTime(time.Now())

	priority := p.Priority
	if priority == "" {
		priority = "medium"
	}
	status := p.Status
	if status == "" {
		status = "todo"
	}

	// Handle nullable FK fields: empty or whitespace-only string means NULL.
	toNullable := func(s string) any {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return strings.TrimSpace(s)
	}
	epicID := toNullable(p.EpicID)
	journeyID := toNullable(p.JourneyID)
	releaseID := toNullable(p.ReleaseID)

	// locked_by defaults to '' via column DEFAULT; CreateTask never sets the
	// lock at construction time (lock acquisition happens later through
	// UpdateTask). Omitting the column from the INSERT keeps the DEFAULT.
	score := taskWSJFArguments(p.Score)
	claimedBy := ""
	var claimed, completed any
	if historical != nil {
		switch model.TaskStatus(status) {
		case model.TaskStatusClaimed, model.TaskStatusInProgress:
			// The envelope omits lease fields. Reconstruct the saved active
			// row's owner from its assignee without creating claim evidence.
			claimedBy = strings.TrimSpace(p.AssignedTo)
			if claimedBy == "" {
				claimedBy = model.SystemAgentID
			}
			p.AssignedTo = claimedBy
			claimed = now
		case model.TaskStatusCompleted:
			// Older interchange envelopes may omit completed_at.
			completed = now
		}
		if !historical.IsZero() {
			completed = formatTime(*historical)
		}
	}
	args := []any{id, p.ProjectID, epicID, journeyID, releaseID, p.Title, p.Description, p.AcceptanceCriteria, status, priority, p.AssignedTo, p.EstimatedHours, now, now, completed, claimedBy, claimed}
	_, err = q.ExecContext(ctx,
		`INSERT INTO tasks (id, project_id, epic_id, journey_id, release_id, title, description, acceptance_criteria, status, priority, assigned_to, estimated_hours, created_at, updated_at, completed_at, claimed_by, claimed_at, `+taskWSJFColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		append(args, score[:]...)...,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("project %s, epic %s, journey %s, or release %s: %w", p.ProjectID, p.EpicID, p.JourneyID, p.ReleaseID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating task: %w", err)
	}

	return getTask(ctx, q, id)
}

func taskWSJFArguments(score *model.TaskWSJF) [6]any {
	if score == nil {
		return [6]any{}
	}
	return [6]any{score.UserValue, score.TimeCriticality, score.RiskReduction, score.JobSize, score.ScoredBy, formatTime(score.ScoredAt)}
}

type taskLifecyclePatch struct {
	status            *model.TaskStatus
	claimedBy         *string
	claimedAt         **time.Time
	completedAt       **time.Time
	assignedTo        *string
	expectedUpdatedAt *time.Time
	audit             storage.TaskLifecycleAudit
}

func lifecyclePatchFromStorageUpdate(p storage.TaskLifecycleUpdate) taskLifecyclePatch {
	patch := taskLifecyclePatch{
		status:            p.Status(),
		claimedBy:         p.ClaimedBy(),
		claimedAt:         p.ClaimedAt(),
		completedAt:       p.CompletedAt(),
		assignedTo:        p.AssignedTo(),
		expectedUpdatedAt: p.ExpectedUpdatedAt(),
	}
	if audited, ok := p.(storage.AuditedTaskLifecycleUpdate); ok {
		patch.audit = audited.LifecycleAudit()
	}
	return patch
}

// updateTask applies a partial data update using optimistic concurrency control.
// Only non-nil fields in the UpdateTaskData are changed. The update checks
// updated_at to detect concurrent modifications, returning model.ErrConflict
// if a race is detected.
func updateTask(ctx context.Context, q querier, id string, p model.UpdateTaskData) (*model.Task, error) {
	return updateTaskRow(ctx, q, id, p, taskLifecyclePatch{}, "", nil)
}

func updateTaskRow(ctx context.Context, q querier, id string, p model.UpdateTaskData, lifecycle taskLifecyclePatch, workflowRoot string, tx *txStore) (*model.Task, error) {
	current, err := getTask(ctx, q, id)
	if err != nil {
		return nil, err // propagates ErrNotFound
	}

	expectedTime, err := resolveTaskExpectedUpdatedAt(id, p, lifecycle)
	if err != nil {
		return nil, err
	}

	if !current.UpdatedAt.Equal(expectedTime) {
		return nil, fmt.Errorf("task %s changed while preparing update: %w", id, model.ErrConflict)
	}
	merged := mergeTaskUpdate(current, p, lifecycle)
	history, err := planTaskReleaseHistory(ctx, q, workflowRoot, current, merged, lifecycle, tx)
	if err != nil {
		return nil, err
	}
	if lifecycle.audit.Release.RunEntry != "" && history == nil {
		return current, nil // Exact admission replay.
	}
	if err := validateTaskLifecycleState(merged.status, merged.claimedBy, merged.claimedAt, merged.completedAt); err != nil {
		return nil, err
	}

	task, err := execTaskUpdate(ctx, q, id, merged, expectedTime)
	if err != nil {
		return nil, err
	}
	if err := retireInteractiveClaim(ctx, q, current, task); err != nil {
		return nil, err
	}
	if history != nil {
		if err := writeTaskReleaseHistory(ctx, q, current, task, lifecycle.audit, *history); err != nil {
			return nil, err
		}
	}
	return task, nil
}

func resolveTaskExpectedUpdatedAt(id string, p model.UpdateTaskData, lifecycle taskLifecyclePatch) (time.Time, error) {
	var expectedTime time.Time
	if p.ExpectedUpdatedAt != nil {
		expectedTime = *p.ExpectedUpdatedAt
	}
	if lifecycle.expectedUpdatedAt != nil {
		expectedTime = *lifecycle.expectedUpdatedAt
	}
	if expectedTime.IsZero() {
		return time.Time{}, fmt.Errorf("update task %s requires ExpectedUpdatedAt (OCC token): %w", id, model.ErrInvalid)
	}
	return expectedTime, nil
}

// mergedTaskFields collects the resolved column values for an update, with
// caller-supplied data and lifecycle patches overlayed on the current row.
type mergedTaskFields struct {
	title              string
	description        string
	acceptanceCriteria string
	status             model.TaskStatus
	priority           string
	assignedTo         string
	claimedBy          string
	lockedBy           string
	epicID             string
	journeyID          string
	releaseID          string
	estimatedHours     float64
	score              *model.TaskWSJF
	claimedAt          *time.Time
	completedAt        *time.Time
}

func mergeTaskUpdate(current *model.Task, p model.UpdateTaskData, lifecycle taskLifecyclePatch) mergedTaskFields {
	out := mergedTaskFields{
		title:              current.Title,
		description:        current.Description,
		acceptanceCriteria: current.AcceptanceCriteria,
		status:             current.Status,
		priority:           current.Priority,
		assignedTo:         current.AssignedTo,
		claimedBy:          current.ClaimedBy,
		lockedBy:           current.LockedBy,
		epicID:             current.EpicID,
		journeyID:          current.JourneyID,
		releaseID:          current.ReleaseID,
		estimatedHours:     current.EstimatedHours,
		score:              current.TaskWSJF,
		claimedAt:          current.ClaimedAt,
		completedAt:        current.CompletedAt,
	}
	if p.Title != nil {
		out.title = *p.Title
	}
	if p.Description != nil {
		out.description = *p.Description
	}
	if p.AcceptanceCriteria != nil {
		out.acceptanceCriteria = *p.AcceptanceCriteria
	}
	if lifecycle.status != nil {
		out.status = *lifecycle.status
	}
	if p.Priority != nil {
		out.priority = *p.Priority
	}
	if p.AssignedTo != nil {
		out.assignedTo = *p.AssignedTo
	}
	if lifecycle.assignedTo != nil {
		out.assignedTo = *lifecycle.assignedTo
	}
	if lifecycle.claimedBy != nil {
		out.claimedBy = *lifecycle.claimedBy
	}
	if p.LockedBy != nil {
		out.lockedBy = *p.LockedBy
	}
	if p.EpicID != nil {
		out.epicID = *p.EpicID
	}
	if p.JourneyID != nil {
		out.journeyID = *p.JourneyID
	}
	if p.ReleaseID != nil {
		out.releaseID = *p.ReleaseID
	}
	if p.EstimatedHours != nil {
		out.estimatedHours = *p.EstimatedHours
	}
	if p.Score != nil {
		out.score = *p.Score
	}
	// Double-pointer ClaimedAt/CompletedAt: nil = no change, non-nil = set or clear.
	if lifecycle.claimedAt != nil {
		out.claimedAt = *lifecycle.claimedAt
	}
	if lifecycle.completedAt != nil {
		out.completedAt = *lifecycle.completedAt
	}
	return out
}

// execTaskUpdate performs the optimistic-concurrency UPDATE and returns the
// post-write row in a single round-trip via a RETURNING clause (modernc sqlite
// supports RETURNING). This avoids a follow-up getTask read: the overlay read
// in updateTaskRow plus this write are the only DB touches per update. The OCC
// predicate (WHERE id = ? AND updated_at = ?) is unchanged; when it matches no
// row the RETURNING scan yields sql.ErrNoRows, which we map to model.ErrConflict
// to preserve the lost-update contract.
func execTaskUpdate(ctx context.Context, q querier, id string, m mergedTaskFields, expectedTime time.Time) (*model.Task, error) {
	trimmedEpicID := strings.TrimSpace(m.epicID)
	var dbEpicID any
	if trimmedEpicID != "" {
		dbEpicID = trimmedEpicID
	}
	trimmedJourneyID := strings.TrimSpace(m.journeyID)
	var dbJourneyID any
	if trimmedJourneyID != "" {
		dbJourneyID = trimmedJourneyID
	}
	trimmedReleaseID := strings.TrimSpace(m.releaseID)
	var dbReleaseID any
	if trimmedReleaseID != "" {
		dbReleaseID = trimmedReleaseID
	}
	var dbClaimedAt any
	if m.claimedAt != nil {
		dbClaimedAt = formatTime(*m.claimedAt)
	}
	var dbCompletedAt any
	if m.completedAt != nil {
		dbCompletedAt = formatTime(*m.completedAt)
	}
	newUpdatedAt := formatTime(time.Now())
	oldUpdatedAt := formatTime(expectedTime)

	// Share the task read projection so RETURNING reconstructs the full row.
	guardSQL, guardBinding := adhocTaskMutationSQL(ctx)
	dispatchSQL, dispatchArgs := assertDispatchTaskLifecycleOwner(q, id)
	args := []any{m.title, m.description, m.acceptanceCriteria, m.status, m.priority, m.assignedTo, m.claimedBy, m.lockedBy, dbEpicID, dbJourneyID, dbReleaseID, dbClaimedAt, m.estimatedHours, dbCompletedAt, newUpdatedAt}
	score := taskWSJFArguments(m.score)
	args = append(args, score[:]...)
	args = append(args, id, oldUpdatedAt, guardBinding, m.status, m.claimedBy, m.lockedBy, dbClaimedAt, dbCompletedAt)
	args = append(args, dispatchArgs...)
	row := q.QueryRowContext(ctx,
		`UPDATE tasks SET title = ?, description = ?, acceptance_criteria = ?,
			status = ?, priority = ?,
			assigned_to = ?, claimed_by = ?, locked_by = ?, epic_id = ?, journey_id = ?,
			release_id = ?, claimed_at = ?,
			estimated_hours = ?, completed_at = ?, updated_at = ?,
			wsjf_user_value = ?, wsjf_time_criticality = ?, wsjf_risk_reduction = ?, wsjf_job_size = ?,
			wsjf_scored_by = ?, wsjf_scored_at = ?
		 WHERE id = ? AND updated_at = ? AND `+guardSQL+`
   AND ((status=? AND COALESCE(claimed_by,'')=? AND COALESCE(locked_by,'')=? AND claimed_at IS ? AND completed_at IS ?) OR `+dispatchSQL+`)
		 RETURNING `+taskReadColumns,
		args...,
	)

	t, err := scanTaskTolerant(row)
	if err != nil {
		// No row matched the OCC predicate: the row was concurrently modified
		// (updated_at advanced) or deleted. Preserve the lost-update contract by
		// reporting ErrConflict, identical to the prior rows-affected==0 check.
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("task %s: %w", id, model.ErrConflict)
		}
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("epic %s, journey %s, or release %s: %w", m.epicID, m.journeyID, m.releaseID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("updating task %s: %w", id, decisionClaimError(err))
	}
	return &t, nil
}

// batchUpdateTasks applies an update to all tasks matching the filter in a single
// UPDATE statement. Unlike per-row OCC updates, this uses filter conditions
// directly (no updated_at check) because per-row OCC is impractical for batch
// operations. Returns the number of affected rows.
func batchUpdateTasks(ctx context.Context, q querier, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error) {
	var setClauses []string
	var setArgs []any
	now := formatTime(time.Now())

	if update.Status != nil {
		return 0, fmt.Errorf("batch updating task status is unsupported; use TaskService lifecycle operations: %w", model.ErrInvalid)
	}
	// Reject batch fields the storage layer cannot apply. Silent drops are
	// worse than loud rejects: NeedsDesign is translated into a status
	// transition by TaskService.BatchUpdate, and Description/AcceptanceCriteria
	// are intentionally single-task-only (see model.BatchTaskUpdate doc).
	// If those fields reach storage, the caller has bypassed the service
	// layer or the service forgot to clear them — either way, fail fast
	// so the bug surfaces immediately.
	if update.NeedsDesign != nil {
		return 0, fmt.Errorf("batch updating needs_design at the storage layer is unsupported; use TaskService.BatchUpdate which translates it to a status transition: %w", model.ErrInvalid)
	}
	if update.Description != nil {
		return 0, fmt.Errorf("batch updating description is unsupported; use single-task update: %w", model.ErrInvalid)
	}
	if update.AcceptanceCriteria != nil {
		return 0, fmt.Errorf("batch updating acceptance_criteria is unsupported; use single-task update: %w", model.ErrInvalid)
	}
	if update.Priority != nil {
		setClauses = append(setClauses, "priority = ?")
		setArgs = append(setArgs, *update.Priority)
	}
	if update.AssignedTo != nil {
		setClauses = append(setClauses, "assigned_to = ?")
		setArgs = append(setArgs, *update.AssignedTo)
	}
	if update.ReleaseID != nil {
		trimmed := strings.TrimSpace(*update.ReleaseID)
		if trimmed == "" {
			setClauses = append(setClauses, "release_id = NULL")
		} else {
			setClauses = append(setClauses, "release_id = ?")
			setArgs = append(setArgs, trimmed)
		}
	}
	if update.EstimatedHours != nil {
		setClauses = append(setClauses, "estimated_hours = ?")
		setArgs = append(setArgs, *update.EstimatedHours)
	}

	// Always bump updated_at.
	setClauses = append(setClauses, "updated_at = ?")
	setArgs = append(setArgs, now)

	where, whereArgs, err := batchTaskUpdateWhere(filter)
	if err != nil {
		return 0, err
	}
	query := "UPDATE tasks SET " + strings.Join(setClauses, ", ") + " WHERE " + where

	args := append(setArgs, whereArgs...)
	result, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("batch updating tasks: %w", decisionClaimError(err))
	}

	n, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("checking rows affected for batch update: %w", err)
	}

	return int(n), nil
}
func batchTaskUpdateWhere(filter model.BatchTaskFilter) (string, []any, error) {
	var whereClauses []string
	var whereArgs []any

	// When the batchupdate runner has captured the target row IDs
	// (post-status-transition data update step), it routes the update
	// by ID and the scalar filter fields are deliberately ignored. The
	// runner has already enforced the caller's scope when it collected
	// those IDs, and re-applying a status filter here would silently
	// drop rows the transition moved out of the original status set.
	if len(filter.IDs) > 0 {
		placeholders := strings.Repeat("?,", len(filter.IDs))
		placeholders = placeholders[:len(placeholders)-1]
		whereClauses = append(whereClauses, "id IN ("+placeholders+")")
		for _, id := range filter.IDs {
			whereArgs = append(whereArgs, id)
		}
	} else {
		if filter.ProjectID != "" {
			whereClauses = append(whereClauses, "project_id = ?")
			whereArgs = append(whereArgs, filter.ProjectID)
		}
		if filter.ReleaseID != "" {
			whereClauses = append(whereClauses, "release_id = ?")
			whereArgs = append(whereArgs, filter.ReleaseID)
		}
		if filter.Status != "" {
			whereClauses = append(whereClauses, "status = ?")
			whereArgs = append(whereArgs, string(filter.Status))
		}
	}
	if len(whereClauses) == 0 {
		return "", nil, fmt.Errorf("batch filter must have at least one condition: %w", model.ErrInvalid)
	}

	return strings.Join(whereClauses, " AND ") + " AND " + poolTaskExclusiveSQL("tasks.id"), whereArgs, nil
}

// validateTaskLifecycleState checks the internal consistency of a task's
// lifecycle fields.
func validateTaskLifecycleState(status model.TaskStatus, claimedBy string, claimedAt, completedAt *time.Time) error {
	switch status {
	case "claimed":
		if strings.TrimSpace(claimedBy) == "" {
			return fmt.Errorf("%s: %w", "claimed task requires non-empty claimed_by", model.ErrInvalid)
		}
		if claimedAt == nil {
			return fmt.Errorf("%s: %w", "claimed task requires claimed_at", model.ErrInvalid)
		}
	case "in_progress":
		// An in_progress task is actively owned, exactly like a claimed one.
		// claimed_at is NOT required here. The guarded claimed -> in_progress
		// transition carries the existing claim without re-stamping claimed_at.
		// Requiring a non-empty claimed_by is the
		// structural prevention for the stale empty-agent claim trap:
		// without it, a task could land in_progress with claimed_by="" and
		// become uncompletable through every legitimate path.
		if strings.TrimSpace(claimedBy) == "" {
			return fmt.Errorf("%s: %w", "in_progress task requires non-empty claimed_by", model.ErrInvalid)
		}
	case "completed":
		if completedAt == nil {
			return fmt.Errorf("%s: %w", "completed task requires completed_at", model.ErrInvalid)
		}
		if strings.TrimSpace(claimedBy) != "" || claimedAt != nil {
			return fmt.Errorf("%s: %w", "completed task requires claim fields to be cleared", model.ErrInvalid)
		}
	}
	return nil
}

// deleteTask removes a task by ID.
// Returns model.ErrNotFound if no task exists with the given ID.
func deleteTask(ctx context.Context, q querier, id string) error {
	if err := assertDispatchTaskDeletable(ctx, q, id); err != nil {
		return err
	}
	// Cascade dependency rows where this task is either the source
	// (task_id) or the target (depends_on_task_id). Without this, the
	// orphan rows survive and the next plan-review surfaces them as
	// "stale task ID" findings. The cascade runs BEFORE the tasks
	// DELETE so that if the cascade fails the task row is preserved —
	// we'd rather have a non-deleted task than a task deleted with
	// orphan dep rows.
	if _, err := q.ExecContext(ctx,
		"DELETE FROM task_dependencies WHERE task_id = ? OR depends_on_task_id = ?",
		id, id,
	); err != nil {
		return fmt.Errorf("cascading dependencies for task %s: %w", id, err)
	}

	result, err := q.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting task %s: %w", id, decisionClaimError(err))
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for task %s", id),
		fmt.Errorf("task %s: %w", id, model.ErrNotFound),
	); err != nil {
		return err
	}

	return nil
}

func (s *SQLiteStore) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	return listTasks(ctx, s.db, filter)
}

func (s *SQLiteStore) ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error) {
	return listTasksForReleases(ctx, s.db, releaseIDs)
}

func (s *SQLiteStore) CountReleaseTasksByStatus(ctx context.Context, releaseID string) (map[model.TaskStatus]int, error) {
	return countReleaseTasksByStatus(ctx, s.db, releaseID)
}

func (s *SQLiteStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	return getTask(ctx, s.db, id)
}

func (s *SQLiteStore) ListReclaimableClaimedTasks(ctx context.Context, cutoff time.Time) ([]model.Task, error) {
	return listReclaimableClaimedTasks(ctx, s.db, cutoff)
}

func (s *SQLiteStore) CountMalformedTaskLifecycleRows(ctx context.Context) (int, error) {
	return countMalformedTaskLifecycleRows(ctx, s.db)
}

func (s *SQLiteStore) CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error) {
	if err := checkTaskCreationStatus(ctx, s.db, s.WorkflowProjectRoot(), p); err != nil {
		return nil, err
	}
	task, err := createTask(ctx, s.db, p, nil)
	if err != nil {
		return nil, err
	}
	s.maybeExport("tasks", task.ID, task)
	return task, nil
}

type sqliteTaskLifecycleUpdate struct {
	audit             storage.TaskLifecycleAudit
	status            *model.TaskStatus
	claimedBy         *string
	claimedAt         **time.Time
	completedAt       **time.Time
	assignedTo        *string
	expectedUpdatedAt *time.Time
}

func (u sqliteTaskLifecycleUpdate) LifecycleAudit() storage.TaskLifecycleAudit { return u.audit }

func (u sqliteTaskLifecycleUpdate) Status() *model.TaskStatus     { return u.status }
func (u sqliteTaskLifecycleUpdate) ClaimedBy() *string            { return u.claimedBy }
func (u sqliteTaskLifecycleUpdate) ClaimedAt() **time.Time        { return u.claimedAt }
func (u sqliteTaskLifecycleUpdate) CompletedAt() **time.Time      { return u.completedAt }
func (u sqliteTaskLifecycleUpdate) AssignedTo() *string           { return u.assignedTo }
func (u sqliteTaskLifecycleUpdate) ExpectedUpdatedAt() *time.Time { return u.expectedUpdatedAt }

func (s *SQLiteStore) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	task, err := updateTask(ctx, s.db, id, p)
	if err != nil {
		return nil, err
	}
	s.maybeExport("tasks", task.ID, task)
	return task, nil
}

func (s *SQLiteStore) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	var task *model.Task
	err := s.WithTx(ctx, func(store storage.Store) error {
		tx := store.(*txStore)
		var err error
		task, err = tx.UpdateTaskLifecycle(ctx, id, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return task, nil
}

func (s *SQLiteStore) ClaimTaskLifecycle(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	return s.claimTask(ctx, taskID, agentID, expectedUpdatedAt)
}

func (s *SQLiteStore) claimTask(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	if strings.TrimSpace(agentID) == "" {
		return nil, fmt.Errorf("claim task %s: agentID is required: %w", taskID, model.ErrInvalid)
	}
	claimed := model.TaskStatusClaimed
	now := time.Now()
	nowPtr := &now
	return s.UpdateTaskLifecycle(ctx, taskID, sqliteTaskLifecycleUpdate{
		status:            &claimed,
		claimedBy:         &agentID,
		assignedTo:        &agentID,
		claimedAt:         &nowPtr,
		expectedUpdatedAt: expectedUpdatedAt,
	})
}

func (s *SQLiteStore) DeleteTask(ctx context.Context, id string) error {
	// The cascade in deleteTask runs as two separate ExecContext
	// statements (DELETE FROM task_dependencies, DELETE FROM tasks).
	// Wrap them in a single transaction so a crash or constraint
	// violation between the two statements cannot leave the database
	// half-deleted (tasks gone but orphan dep rows surviving). The
	// txStore.DeleteTask path (used inside WithTx) already runs inside
	// the caller's tx so it does not need its own wrap.
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return fmt.Errorf("begin tx for delete task %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteTask(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete task %s: %w", id, err)
	}
	s.maybeRemoveExport("tasks", id)
	return nil
}

func (s *SQLiteStore) BatchUpdateTasks(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error) {
	return batchUpdateTasks(ctx, s.db, filter, update)
}

// BulkUpdateTaskLifecycle implements storage.TaskBulkLifecycleStore.
// Runs all patches in a single WithTx so the N+1 UpdateTaskLifecycle
// pattern collapses to one commit while per-row OCC and lifecycle
// invariant validation are preserved. Returns len(patches) on success
// or 0 on rollback.
func (s *SQLiteStore) BulkUpdateTaskLifecycle(ctx context.Context, patches []storage.BulkTaskLifecyclePatch) (int, error) {
	if len(patches) == 0 {
		return 0, nil
	}
	applied := 0
	err := s.WithTx(ctx, func(store storage.Store) error {
		tx := store.(*txStore)
		var err error
		applied, err = tx.BulkUpdateTaskLifecycle(ctx, patches)
		return err
	})
	if err != nil {
		return 0, err
	}
	return applied, nil
}

func (t *txStore) BulkUpdateTaskLifecycle(ctx context.Context, patches []storage.BulkTaskLifecyclePatch) (int, error) {
	for _, p := range patches {
		patch := bulkPatchToLifecycleUpdate(p)
		var err error
		if p.ReleaseID != nil {
			_, err = t.UpdateTaskDataAndLifecycle(ctx, p.TaskID, model.UpdateTaskData{ReleaseID: p.ReleaseID}, patch)
		} else {
			_, err = t.UpdateTaskLifecycle(ctx, p.TaskID, patch)
		}
		if err != nil {
			return 0, fmt.Errorf("bulk lifecycle update task %s: %w", p.TaskID, err)
		}
	}
	return len(patches), nil
}

// bulkPatchToLifecycleUpdate translates a BulkTaskLifecyclePatch into
// the per-row sqliteTaskLifecycleUpdate envelope so the two paths
// produce identical row-level writes.
func bulkPatchToLifecycleUpdate(p storage.BulkTaskLifecyclePatch) sqliteTaskLifecycleUpdate {
	status := p.NewStatus
	ua := p.ExpectedUpdatedAt
	patch := sqliteTaskLifecycleUpdate{
		audit:             p.Audit,
		status:            &status,
		expectedUpdatedAt: &ua,
	}
	if p.EnteringCompleted {
		empty := ""
		var nilTime *time.Time
		now := time.Now()
		nowPtr := &now
		patch.claimedBy = &empty
		patch.claimedAt = &nilTime
		patch.completedAt = &nowPtr
	} else if p.LeavingCompleted {
		var nilTime *time.Time
		patch.completedAt = &nilTime
	}
	return patch
}

func (t *txStore) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	return listTasks(ctx, t.tx, filter)
}

func (t *txStore) ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error) {
	return listTasksForReleases(ctx, t.tx, releaseIDs)
}

func (t *txStore) CountReleaseTasksByStatus(ctx context.Context, releaseID string) (map[model.TaskStatus]int, error) {
	return countReleaseTasksByStatus(ctx, t.tx, releaseID)
}

func (t *txStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	return getTask(ctx, t.tx, id)
}

func (t *txStore) ListReclaimableClaimedTasks(ctx context.Context, cutoff time.Time) ([]model.Task, error) {
	return listReclaimableClaimedTasks(ctx, t.tx, cutoff)
}

func (t *txStore) CountMalformedTaskLifecycleRows(ctx context.Context) (int, error) {
	return countMalformedTaskLifecycleRows(ctx, t.tx)
}

func (t *txStore) CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error) {
	if err := checkTaskCreationStatus(ctx, t.tx, t.WorkflowProjectRoot(), p); err != nil {
		return nil, err
	}
	return t.insertTask(ctx, p, nil)
}

func (t *txStore) CreateHistoricalTask(ctx context.Context, p model.CreateTask, completedAt time.Time) (*model.Task, error) {
	return t.insertTask(ctx, p, &completedAt)
}

func (t *txStore) insertTask(ctx context.Context, p model.CreateTask, historical *time.Time) (*model.Task, error) {
	task, err := createTask(ctx, t.tx, p, historical)
	if err != nil {
		return nil, err
	}
	t.maybeExport("tasks", task.ID, task)
	return task, nil
}

func (t *txStore) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	task, err := updateTask(ctx, t.dispatchQuery(), id, p)
	if err != nil {
		return nil, err
	}
	t.maybeExport("tasks", task.ID, task)
	return task, nil
}

func (t *txStore) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	task, err := updateTaskRow(ctx, t.dispatchQuery(), id, model.UpdateTaskData{}, lifecyclePatchFromStorageUpdate(p), t.WorkflowProjectRoot(), t)
	if err != nil {
		return nil, err
	}
	if p.Status() != nil {
		if err := t.closeTaskWorkSessions(ctx, id, *p.Status()); err != nil {
			return nil, err
		}
	}
	t.maybeExport("tasks", task.ID, task)
	return task, nil
}

func (t *txStore) ClaimTaskLifecycle(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	return t.claimTask(ctx, taskID, agentID, expectedUpdatedAt)
}

func (t *txStore) claimTask(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	if strings.TrimSpace(agentID) == "" {
		return nil, fmt.Errorf("claim task %s: agentID is required: %w", taskID, model.ErrInvalid)
	}
	claimed := model.TaskStatusClaimed
	now := time.Now()
	nowPtr := &now
	return t.UpdateTaskLifecycle(ctx, taskID, sqliteTaskLifecycleUpdate{
		status:            &claimed,
		claimedBy:         &agentID,
		assignedTo:        &agentID,
		claimedAt:         &nowPtr,
		expectedUpdatedAt: expectedUpdatedAt,
	})
}

func (t *txStore) DeleteTask(ctx context.Context, id string) error {
	if err := deleteTask(ctx, t.tx, id); err != nil {
		return err
	}
	t.maybeRemoveExport("tasks", id)
	return nil
}

func (t *txStore) BatchUpdateTasks(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error) {
	return batchUpdateTasks(ctx, t.tx, filter, update)
}
