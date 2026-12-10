package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

// CheckLease reads current authority, not the retained holder of a terminal row.
// Full acquisition fencing is supplied by CheckLeaseRef; this row-only
// compatibility seam must not be used to authorize a new mutation.
func (l *SQLiteTaskLeaser) CheckLease(ctx context.Context, rowID string) (executor.LeaseLossReason, error) {
	var status, owner string
	var valid int
	err := l.db.QueryRowContext(ctx, `SELECT status,COALESCE(leased_by,''),CASE WHEN `+normalizedQueueExpiry("lease_expires_at")+` > ? THEN 1 ELSE 0 END FROM task_queue WHERE id=?`, timefmt.Format(l.now().UTC()), rowID).Scan(&status, &owner, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return executor.LeaseLossNotFound, nil
	}
	if err != nil {
		return "", err
	}
	if status != queueStatusLeased {
		return executor.LeaseLossNotFound, nil
	}
	if owner != l.workerID {
		return executor.LeaseLossOwnerMismatch, nil
	}
	if valid == 0 {
		return executor.LeaseLossExpired, nil
	}
	return "", nil
}

// LeaseTaskIdentity resolves error correlation only. It never grants authority.
func (l *SQLiteTaskLeaser) LeaseTaskIdentity(ctx context.Context, ref executor.LeaseRef) (string, error) {
	var taskID string
	err := l.db.QueryRowContext(ctx, `SELECT task_id FROM task_queue WHERE id=?`, ref.Token).Scan(&taskID)
	return taskID, err
}
