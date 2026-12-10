package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// scanWorkLog scans a work log row from either *sql.Row or *sql.Rows.
func scanWorkLog(s scanner) (model.WorkLog, error) {
	var w model.WorkLog
	var createdAt string
	var taskID sql.NullString

	err := s.Scan(&w.ID, &taskID, &w.AgentName, &w.EventType, &w.Summary, &createdAt)
	if err != nil {
		return model.WorkLog{}, err
	}

	if taskID.Valid {
		w.TaskID = taskID.String
	}

	w.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.WorkLog{}, fmt.Errorf("parsing created_at: %w", err)
	}

	return w, nil
}

// createWorkLog inserts a new work log entry and returns the created entity.
func createWorkLog(ctx context.Context, q querier, p model.CreateWorkLog) (*model.WorkLog, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating work log: %w", err)
	}
	createdAt := formatTime(time.Now())
	if p.CreatedAt != nil {
		createdAt = formatTime(*p.CreatedAt)
	}

	// task_id is nullable: pass nil for empty string.
	var taskID any
	if p.TaskID != "" {
		taskID = p.TaskID
	}

	_, err = q.ExecContext(ctx,
		`INSERT INTO work_logs (id, task_id, agent_name, event_type, summary, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		id, taskID, p.AgentName, p.EventType, p.Summary, createdAt,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("task %s: %w", p.TaskID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating work log: %w", err)
	}

	// Re-read to get the full entity with parsed timestamp.
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, agent_name, event_type, summary, created_at
		 FROM work_logs WHERE id = ?`,
		id,
	)
	wl, err := scanWorkLog(row)
	if err != nil {
		return nil, fmt.Errorf("reading created work log: %w", err)
	}
	return &wl, nil
}

// listWorkLogs returns work log entries matching the given filter.
// Results are ordered chronologically (oldest first).
func listWorkLogs(ctx context.Context, q querier, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	query := `SELECT id, task_id, agent_name, event_type, summary, created_at
		FROM work_logs`
	var args []any
	var conditions []string

	if filter.TaskID != "" {
		conditions = append(conditions, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.AgentName != "" {
		conditions = append(conditions, "agent_name = ?")
		args = append(args, filter.AgentName)
	}

	// Chronological order (oldest first). rowid (monotonic insertion order) is a
	// deterministic secondary key so rows whose created_at timestamps collide at
	// the same instant (RFC3339Nano ties under coarse clock resolution / high
	// write throughput) still order stably.
	return finishListOrdered(ctx, q, query, conditions, args,
		" ORDER BY created_at ASC, rowid ASC", filter.Limit, filter.Offset,
		listLabels{singular: "work log", plural: "work logs"}, scanWorkLog)
}

func (s *SQLiteStore) CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error) {
	return createWorkLog(ctx, s.db, p)
}

func (s *SQLiteStore) ListWorkLogs(ctx context.Context, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	return listWorkLogs(ctx, s.db, filter)
}

func (t *txStore) CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error) {
	return createWorkLog(ctx, t.tx, p)
}

func (t *txStore) ListWorkLogs(ctx context.Context, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	return listWorkLogs(ctx, t.tx, filter)
}
