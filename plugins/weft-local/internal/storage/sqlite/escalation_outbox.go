package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"
	"wefthq.dev/weft/internal/daemon/escalation"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.EscalationOutboxStore = (*SQLiteStore)(nil)

func validatePendingEscalation(taskID string, p *storage.PendingEscalation) error {
	if p == nil {
		return nil
	}
	if p.PauseID == "" || p.TaskID != taskID || !filepath.IsAbs(p.ProjectRoot) || p.PayloadVersion != 1 || !json.Valid(p.EventJSON) || p.CreatedAt.IsZero() {
		return fmt.Errorf("invalid pending escalation: %w", model.ErrInvalid)
	}
	return nil
}

// escalationWorktreePath reads the same metadata key the recovery-reference
// scan reads, so an escalation and a prune agree on the path they name.
func escalationWorktreePath(raw json.RawMessage) string {
	var event executor.EscalationEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return ""
	}
	return event.Metadata["worktree_path"]
}

func (t *txStore) insertPendingEscalation(ctx context.Context, p *storage.PendingEscalation) error {
	if p == nil {
		return nil
	}
	// A live core-pool worktree clearance hold refuses a NEW reference to the
	// path in the SAME transaction that would write it. The shared helper also
	// covers a missing/unparseable/uncanonicalizable worktree_path for the held
	// task, the way worktreeRecoveryReferences does.
	if live, holdErr := liveWorktreeClearanceFor(ctx, t.tx, escalationWorktreePath(p.EventJSON), p.TaskID, time.Now()); holdErr != nil {
		return fmt.Errorf("persist pending escalation: %w", holdErr)
	} else if live {
		return fmt.Errorf("persist pending escalation: %w", ErrWorktreeClearanceHeld)
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO pending_escalations
 (pause_id,task_id,project_root,payload_version,event_json,created_at) VALUES(?,?,?,?,?,?)`,
		p.PauseID, p.TaskID, p.ProjectRoot, p.PayloadVersion, string(p.EventJSON), timefmt.Format(p.CreatedAt))
	if err != nil {
		return fmt.Errorf("persist pending escalation: %w", err)
	}
	return nil
}

// ListPendingEscalations walks an immutable pause-ID keyset. Consumption can
// remove prior pages without shifting the next page as OFFSET would.
func (s *SQLiteStore) ListPendingEscalations(ctx context.Context, afterPauseID string, limit int) ([]storage.PendingEscalation, error) {
	if limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("pending escalation limit must be 1..1000: %w", model.ErrInvalid)
	}
	ctx, cancel := escalation.WithInboxBudget(ctx)
	defer cancel()
	conn, release, err := pinInboxConnection(ctx, s.db, inboxOutbox)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `SELECT pause_id,task_id,project_root,payload_version,event_json,created_at
 FROM pending_escalations WHERE consumed_at IS NULL AND pause_id > ? ORDER BY pause_id LIMIT ?`, afterPauseID, limit)
	if err != nil {
		return nil, escalation.InboxAcquisitionError(ctx, inboxOutbox, err, false)
	}
	defer func() { _ = rows.Close() }()
	result := []storage.PendingEscalation{}
	for rows.Next() {
		p, err := scanPendingEscalation(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	if err := rows.Err(); err != nil {
		return nil, escalation.InboxAcquisitionError(ctx, inboxOutbox, err, false)
	}
	return result, nil
}

func scanPendingEscalation(row interface{ Scan(...any) error }) (storage.PendingEscalation, error) {
	var p storage.PendingEscalation
	var raw, created string
	if err := row.Scan(&p.PauseID, &p.TaskID, &p.ProjectRoot, &p.PayloadVersion, &raw, &created); err != nil {
		return p, err
	}
	p.EventJSON = json.RawMessage(raw)
	var err error
	p.CreatedAt, err = timefmt.Parse(created)
	return p, err
}

// DeliverPendingEscalation holds a cross-process writer lock through external
// delivery and consumption. External resources must already be open; callback
// code may not query this SDLC store or migrate/open another database.
func (s *SQLiteStore) DeliverPendingEscalation(ctx context.Context, pauseID string, deliver func(storage.PendingEscalation) error) error {
	if pauseID == "" || deliver == nil {
		return fmt.Errorf("delivery requires identity and callback: %w", model.ErrInvalid)
	}
	ctx, cancel := escalation.WithInboxBudget(ctx)
	defer cancel()
	tx, release, err := s.reserveEscalationDelivery(ctx, pauseID)
	if err != nil {
		return err
	}
	defer release()
	defer func() { _ = tx.Rollback() }()
	var consumed sql.NullString
	if err = tx.QueryRowContext(ctx, `SELECT consumed_at FROM pending_escalations WHERE pause_id=?`, pauseID).Scan(&consumed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("pending escalation %s: %w", pauseID, model.ErrNotFound)
		}
		return err
	}
	if consumed.Valid {
		return tx.Commit()
	}
	p, err := scanPendingEscalation(tx.QueryRowContext(ctx, `SELECT pause_id,task_id,project_root,payload_version,event_json,created_at FROM pending_escalations WHERE pause_id=?`, pauseID))
	if err != nil {
		return err
	}
	if err = deliver(p); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE pending_escalations SET consumed_at=? WHERE pause_id=? AND consumed_at IS NULL`, timefmt.Format(time.Now()), pauseID)
	if err != nil {
		return fmt.Errorf("consume pending escalation: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return model.ErrConflict
	}
	return tx.Commit()
}

// reserveEscalationDelivery keeps the first statement a write and only retries
// lock contention before any external delivery can have occurred.
func (s *SQLiteStore) reserveEscalationDelivery(ctx context.Context, pauseID string) (*storeTx, func(), error) {
	const reserve = `UPDATE pending_escalations SET pause_id=pause_id WHERE pause_id=? AND consumed_at IS NULL`
	conn, release, err := pinInboxConnection(ctx, s.db, inboxOutbox)
	if err != nil {
		return nil, nil, err
	}
	var last error
	for {
		tx, err := BeginConnTx(ctx, conn, nil)
		if err == nil {
			if _, err = tx.ExecContext(ctx, reserve, pauseID); err == nil {
				return tx, release, nil
			}
			_ = tx.Rollback()
		}
		if !IsRetryableBusy(err) {
			release()
			if last != nil && errors.Is(err, context.DeadlineExceeded) {
				err = errors.Join(err, last)
			}
			return nil, nil, escalation.InboxAcquisitionError(ctx, inboxOutbox, err, false)
		}
		last = err
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			release()
			return nil, nil, escalation.InboxAcquisitionError(ctx, inboxOutbox, errors.Join(ctx.Err(), last), true)
		case <-timer.C:
		}
	}
}
