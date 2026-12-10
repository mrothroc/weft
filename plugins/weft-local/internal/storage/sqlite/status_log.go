package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// scanStatusTransition scans a status transition row from either *sql.Row or *sql.Rows.
func scanStatusTransition(s scanner) (model.StatusTransition, error) {
	var st model.StatusTransition
	var changedAt string
	var payload sql.NullString

	err := s.Scan(&st.ID, &st.TaskID, &st.FromStatus, &st.ToStatus,
		&st.ChangedBy, &changedAt, &st.Reason, &payload)
	if err != nil {
		return model.StatusTransition{}, err
	}

	st.ChangedAt, err = time.Parse(time.RFC3339Nano, changedAt)
	if err != nil {
		return model.StatusTransition{}, fmt.Errorf("parsing changed_at: %w", err)
	}

	if payload.Valid {
		st.ActionAudit = new(taskaudit.ActionAudit)
		if err := json.Unmarshal([]byte(payload.String), st.ActionAudit); err != nil {
			return model.StatusTransition{}, fmt.Errorf("decoding task action audit: %w", err)
		}
	}
	return st, nil
}

// statusLogColumns is the task_status_log column list shared by the single-row
// and batch insert paths so the placeholder/argument ordering stays in sync.
const statusLogColumns = "id, task_id, from_status, to_status, changed_by, changed_at, reason"

// statusLogInsertParams is the number of bound parameters per task_status_log
// row (one per column in statusLogColumns).
const statusLogInsertParams = 7

// statusLogBatchChunk caps the number of rows per multi-row INSERT. SQLite's
// default SQLITE_MAX_VARIABLE_NUMBER is 999, so at statusLogInsertParams bound
// values per row the statement must stay under 999/7 ≈ 142 rows. 100 leaves a
// safe margin while keeping the insert count low for typical batches.
const statusLogBatchChunk = 100

// batchCreateStatusTransitions inserts the given status transitions using
// multi-row INSERTs. The batch interface returns no records, so unlike
// createStatusTransition it skips the per-row SELECT re-read. Rows are chunked
// to stay under SQLite's bound-variable limit (see statusLogBatchChunk); callers
// run this inside a transaction so a FK violation in any chunk rolls back the
// whole batch, preserving the all-or-nothing contract. A FK error is mapped to
// model.ErrNotFound to match the per-row path. All rows in a batch share one
// changed_at timestamp.
func batchCreateStatusTransitions(ctx context.Context, q querier, ps []model.CreateStatusTransition) error {
	if len(ps) == 0 {
		return nil
	}

	now := formatTime(time.Now())

	for start := 0; start < len(ps); start += statusLogBatchChunk {
		end := start + statusLogBatchChunk
		if end > len(ps) {
			end = len(ps)
		}
		chunk := ps[start:end]

		placeholders := make([]string, 0, len(chunk))
		args := make([]any, 0, len(chunk)*statusLogInsertParams)
		for _, p := range chunk {
			id, err := model.GenerateID()
			if err != nil {
				return fmt.Errorf("creating status transition: %w", err)
			}
			placeholders = append(placeholders, "(?, ?, ?, ?, ?, ?, ?)")
			args = append(args, id, p.TaskID, p.FromStatus, p.ToStatus, p.ChangedBy, now, p.Reason)
		}

		query := `INSERT INTO task_status_log (` + statusLogColumns + `)
		 VALUES ` + strings.Join(placeholders, ", ")

		if _, err := q.ExecContext(ctx, query, args...); err != nil {
			if isFKConstraintError(err) {
				return fmt.Errorf("batch status transition: %w", model.ErrNotFound)
			}
			return fmt.Errorf("creating status transitions: %w", err)
		}
	}
	return nil
}

// createStatusTransition inserts a new status transition record and returns
// the created entity.
func createStatusTransition(ctx context.Context, q querier, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating status transition: %w", err)
	}
	now := formatTime(time.Now())

	_, err = q.ExecContext(ctx,
		`INSERT INTO task_status_log (`+statusLogColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, p.TaskID, p.FromStatus, p.ToStatus, p.ChangedBy, now, p.Reason,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("task %s: %w", p.TaskID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating status transition: %w", err)
	}

	// Re-read to get the full entity with parsed timestamp.
	row := q.QueryRowContext(ctx,
		`SELECT `+statusLogColumns+`, action_audit
		 FROM task_status_log WHERE id = ?`,
		id,
	)
	st, err := scanStatusTransition(row)
	if err != nil {
		return nil, fmt.Errorf("reading created status transition: %w", err)
	}
	return &st, nil
}

const lifecycleHistoryPredicate = "(action_audit IS NULL OR lifecycle_seq IS NOT NULL)"

// listStatusTransitions returns status transitions matching the given filter.
// Results are ordered chronologically (oldest first) unless Descending is set.
func listStatusTransitions(ctx context.Context, q querier, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	query := `SELECT ` + statusLogColumns + `, action_audit
		FROM task_status_log`
	var args []any
	var conditions []string
	if !filter.IncludeApprovalEvents {
		conditions = append(conditions, lifecycleHistoryPredicate)
	}

	if filter.TaskID != "" {
		conditions = append(conditions, "task_id = ?")
		args = append(args, filter.TaskID)
	}

	// rowid (monotonic insertion order) is a deterministic secondary key so rows
	// whose changed_at timestamps collide still order stably. Reverse both keys
	// for descending reads so they are the exact reverse of ascending reads.
	orderBy := " ORDER BY changed_at ASC, rowid ASC"
	if filter.Descending {
		orderBy = " ORDER BY changed_at DESC, rowid DESC"
	}
	return finishListOrdered(ctx, q, query, conditions, args,
		orderBy, filter.Limit, filter.Offset,
		listLabels{singular: "status transition", plural: "status transitions"}, scanStatusTransition)
}

func (s *SQLiteStore) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	return createStatusTransition(ctx, s.db, p)
}

func (s *SQLiteStore) BatchCreateStatusTransitions(ctx context.Context, ps []model.CreateStatusTransition) error {
	if len(ps) == 0 {
		return nil
	}
	// Wrap in a transaction so a large batch chunked across multiple INSERTs is
	// atomic: a FK violation in any chunk rolls back the whole batch. (The
	// txStore path already runs inside a caller-owned transaction.)
	return s.ownTx(ctx, func(txs storage.Store) error {
		batch, ok := txs.(storage.BatchStatusLogStore)
		if !ok {
			return fmt.Errorf("tx store does not implement BatchStatusLogStore")
		}
		return batch.BatchCreateStatusTransitions(ctx, ps)
	})
}

func (s *SQLiteStore) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return listStatusTransitions(ctx, s.db, filter)
}

func (s *SQLiteStore) ListTaskStatusHistory(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	filter.IncludeApprovalEvents = true
	return s.ListStatusTransitions(ctx, filter)
}

func (t *txStore) ListTaskStatusHistory(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	filter.IncludeApprovalEvents = true
	return t.ListStatusTransitions(ctx, filter)
}

func (t *txStore) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	return createStatusTransition(ctx, t.tx, p)
}

func (t *txStore) BatchCreateStatusTransitions(ctx context.Context, ps []model.CreateStatusTransition) error {
	return batchCreateStatusTransitions(ctx, t.tx, ps)
}

func (t *txStore) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return listStatusTransitions(ctx, t.tx, filter)
}
