package sqlite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// scanTaskProgress scans a task progress row from either *sql.Row or *sql.Rows.
func scanTaskProgress(s scanner) (model.TaskProgress, error) {
	var p model.TaskProgress
	var loggedAt string

	err := s.Scan(&p.ID, &p.TaskID, &p.Percentage, &p.Notes, &loggedAt)
	if err != nil {
		return model.TaskProgress{}, err
	}

	p.LoggedAt, err = time.Parse(time.RFC3339Nano, loggedAt)
	if err != nil {
		return model.TaskProgress{}, fmt.Errorf("parsing logged_at: %w", err)
	}

	return p, nil
}

// createTaskProgress inserts a new task progress entry and returns the created entity.
func createTaskProgress(ctx context.Context, q querier, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating task progress: %w", err)
	}
	now := formatTime(time.Now())
	predicate, args := assertDispatchTaskScopeOwner(dispatchOperationQuery(q, "progress", "workflow_state", "gate_evaluation", "diagnostic"), p.TaskID)
	values := []any{id, p.TaskID, p.Percentage, p.Notes, now, p.TaskID}
	values = append(values, args...)
	result, err := q.ExecContext(ctx,
		`INSERT INTO task_progress (id, task_id, percentage, notes, logged_at)
			 SELECT ?, ?, ?, ?, ? FROM tasks WHERE id=? AND `+predicate,
		values...,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("task %s: %w", p.TaskID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating task progress: %w", err)
	}
	if n, e := result.RowsAffected(); e != nil {
		return nil, e
	} else if n != 1 {
		var exists int
		if e := q.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE id=?`, p.TaskID).Scan(&exists); e != nil {
			return nil, e
		}
		if exists == 0 {
			return nil, fmt.Errorf("task %s: %w", p.TaskID, model.ErrNotFound)
		}
		return nil, taskAcquisitionRequired(p.TaskID)
	}

	// Re-read to get the full entity with parsed timestamp.
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, percentage, notes, logged_at
		 FROM task_progress WHERE id = ?`,
		id,
	)
	tp, err := scanTaskProgress(row)
	if err != nil {
		return nil, fmt.Errorf("reading created task progress: %w", err)
	}
	return &tp, nil
}

// listTaskProgress returns task progress entries matching the given filter.
// Results are ordered chronologically (oldest first).
func listTaskProgress(ctx context.Context, q querier, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	query := `SELECT id, task_id, percentage, notes, logged_at
		FROM task_progress`
	var args []any
	var conditions []string

	if filter.ProjectID != "" {
		conditions = append(conditions, "task_id IN (SELECT id FROM tasks WHERE project_id = ?)")
		args = append(args, filter.ProjectID)
	}
	if filter.TaskID != "" {
		conditions = append(conditions, "task_id = ?")
		args = append(args, filter.TaskID)
	}

	if len(filter.TaskIDs) > 0 {
		placeholders := make([]string, len(filter.TaskIDs))
		for i, id := range filter.TaskIDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		conditions = append(conditions, "task_id IN ("+strings.Join(placeholders, ",")+")")
	}

	if !filter.LoggedAfter.IsZero() {
		conditions = append(conditions, "logged_at > ?")
		args = append(args, formatTime(filter.LoggedAfter))
	}

	// Chronological order (oldest first). rowid (monotonic insertion order) is a
	// deterministic secondary key so rows whose logged_at timestamps collide at
	// the same instant still order stably; the fixed-width timestamp format keeps
	// the primary key sound for distinct instants.
	return finishListOrdered(ctx, q, query, conditions, args,
		" ORDER BY logged_at ASC, rowid ASC", filter.Limit, filter.Offset,
		listLabels{singular: "task progress", plural: "task progress"}, scanTaskProgress)
}

func (s *SQLiteStore) CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	return createTaskProgress(ctx, s.db, p)
}

func (s *SQLiteStore) ListTaskProgress(ctx context.Context, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	return listTaskProgress(ctx, s.db, filter)
}

func (t *txStore) CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	return createTaskProgress(ctx, t.dispatchQuery(), p)
}

func (t *txStore) ListTaskProgress(ctx context.Context, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	return listTaskProgress(ctx, t.tx, filter)
}
