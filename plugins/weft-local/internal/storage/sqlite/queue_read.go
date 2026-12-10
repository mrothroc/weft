package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/sqlpaging"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.QueueReader = (*SQLiteStore)(nil)

// ListQueueRows observes the queue without entering any lease/reaper path.
// Filtering precedes pagination; one statement supplies a consistent page.
func (s *SQLiteStore) ListQueueRows(ctx context.Context, f storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
	if f.Limit < 1 || f.Offset < 0 {
		return nil, fmt.Errorf("queue read requires a positive limit and nonnegative offset: %w", model.ErrInvalid)
	}
	conditions := []string{"1=1"}
	args := []any{}
	appendProjectScope(&conditions, &args, "t.project_id", f.ProjectIDs)
	if f.TaskID != "" {
		conditions = append(conditions, "q.task_id = ?")
		args = append(args, f.TaskID)
	}
	if len(f.Statuses) > 0 {
		conditions = append(conditions, "q.status IN ("+strings.TrimSuffix(strings.Repeat("?,", len(f.Statuses)), ",")+")")
		for _, status := range f.Statuses {
			args = append(args, status)
		}
	}
	// q.id is the unique tiebreak: rows are dispatches, so equal created_at
	// values must still page deterministically.
	query := `SELECT q.id, q.task_id, q.status, q.leased_by,
  CAST(q.created_at AS TEXT), CAST(q.leased_at AS TEXT), CAST(q.lease_expires_at AS TEXT),
  CAST(q.terminal_at AS TEXT), CASE WHEN ` + admissionShapePredicate("q.") + ` THEN '' ELSE 'run_identity_required' END
  FROM task_queue q LEFT JOIN tasks t ON t.id = q.task_id
  WHERE ` + strings.Join(conditions, " AND ") + `
  ORDER BY q.created_at ASC, q.id ASC`
	query, args = sqlpaging.Append(query, args, f.Limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read queue: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make([]storage.QueueReadRow, 0)
	for rows.Next() {
		var row storage.QueueReadRow
		var holder, created, leased, expires, terminal sql.NullString
		if err := rows.Scan(&row.ID, &row.TaskID, &row.Status, &holder, &created, &leased, &expires, &terminal, &row.RunIdentityReason); err != nil {
			return nil, fmt.Errorf("scan queue: %w", err)
		}
		if !created.Valid {
			return nil, &storage.QueueReadDataError{QueueID: row.ID, Column: "created_at"}
		}
		stamp, err := parseQueueReadTime(created, row.ID, "created_at")
		if err != nil {
			return nil, err
		}
		row.CreatedAt = *stamp
		if row.LeasedAt, err = parseQueueReadTime(leased, row.ID, "leased_at"); err != nil {
			return nil, err
		}
		if row.LeaseExpiresAt, err = parseQueueReadTime(expires, row.ID, "lease_expires_at"); err != nil {
			return nil, err
		}
		if row.TerminalAt, err = parseQueueReadTime(terminal, row.ID, "terminal_at"); err != nil {
			return nil, err
		}
		if holder.Valid {
			row.LeasedBy = &holder.String
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read queue: %w", err)
	}
	return result, nil
}

// Queue DATETIME columns predate the fixed-width TEXT timestamp contract.
// Decode their SQLite UTC representation without changing persisted bytes.
func parseQueueReadTime(value sql.NullString, id, column string) (*time.Time, error) {
	if !value.Valid {
		return nil, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano} {
		if stamp, err := time.Parse(layout, value.String); err == nil {
			stamp = stamp.UTC()
			return &stamp, nil
		}
	}
	return nil, &storage.QueueReadDataError{QueueID: id, Column: column}
}
