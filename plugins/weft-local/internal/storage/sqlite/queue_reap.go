package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
)

// workStateStatusList renders the allowlist for an IN (...) clause.
func workStateStatusList() string {
	parts := make([]string, 0, len(workStateAllowlist))
	for range workStateAllowlist {
		parts = append(parts, "?")
	}
	return strings.Join(parts, ", ")
}

// skipStateStatusList renders the skip list for a NOT IN (...) clause.
// A status named here is merely paused rather than ended: it stays out of the
// lease allowlist, so its rows are never leased, but it is also exempt from the
// refuse-and-terminalize rule so its rows survive until the task resumes.
func skipStateStatusList() string {
	parts := make([]string, 0, len(blockedStateSkipList))
	for range blockedStateSkipList {
		parts = append(parts, "?")
	}
	return strings.Join(parts, ", ")
}

// reapedRow is one queue row terminalized by the work-state reaper.
// reapedRow holds the reaped queue row's public identity: its task and the
// lease fingerprint. The row id is the lease token and is never logged.
type reapedRow struct {
	leaseID    string
	taskID     string
	taskStatus string
}

// reapRowsOutsideWorkStates terminalizes queue rows that a lease could
// otherwise hand out while their task has left the work states, and reports each
// one.
//
// This is the defence-in-depth half of the leaked-lease fix: even if a task
// write managed to leave its queue row non-terminal (a row written before the
// atomic escalation pause existed, or a future path that ends a task without
// releasing its row), the row can never be leased again, because it is out of
// the candidate set by the time the lease statement runs.
//
// Scope: the candidate window is EXACTLY the window LeaseTask selects from —
// pending rows and EXPIRED leased rows, under the SAME project_root filter — so
// this pass sees only rows the lease could otherwise have handed out. A live
// (unexpired) lease is never touched, which matters because a worker's task
// write (complete, fail, cancel) commits slightly before its own queue sweep:
// reaping that row would fail a row belonging to work that just finished
// successfully. Rows whose task row is absent are left alone: queue-only
// payloads (golden-wire fixtures, ad-hoc dispatches) have no task state to
// consult and lease exactly as before.
func (l *SQLiteTaskLeaser) reapRowsOutsideWorkStates(ctx context.Context, rootFilter string, rootArgs []any) error {
	if err := l.retireExpiredEffects(ctx, "1 "+rootFilter, rootArgs); err != nil {
		return err
	}
	return l.reapQueueRowsOutsideWorkStates(ctx, rootFilter, rootArgs)
}

func (l *SQLiteTaskLeaser) reapQueueRowsOutsideWorkStates(ctx context.Context, rootFilter string, rootArgs []any) error {
	// Hold unreported expired tmpdir runs first: a task disposition cannot
	// discard the retained allocation of a run that never reported.
	if err := l.holdExpiredTmpdirGrants(ctx, rootFilter, rootArgs); err != nil {
		return err
	}
	allow := workStateStatusList()
	skip := skipStateStatusList()

	args := []any{queueStatusPending, queueStatusLeased, timefmt.Format(l.now().UTC())}
	args = append(args, rootArgs...)
	for _, status := range workStateAllowlist {
		args = append(args, string(status))
	}
	for _, status := range blockedStateSkipList {
		args = append(args, string(status))
	}

	// The status predicate must stay identical to the one in LeaseTask; keep
	// the two in lockstep or the reap's reach exceeds the lease's. Refusal is
	// `NOT IN (allowlist) AND NOT IN (skip list)`: every status outside the
	// allowlist is ended work and is refused, EXCEPT the merely-paused ones,
	// whose rows must survive to be leased after the task resumes.
	// A task disposition cannot settle an expired grant's effect evidence.
	// Keep the custody decision made by the expiry sweep.
	predicate := admissionShapePredicate("") + ` AND external_effect_recovery_state IN ('out_of_scope','pre_entry_verified') AND external_effect_recovery_grant IS NULL AND NOT (status='leased' AND process_drain_hold_required=1) AND (status = ?
       OR (status = ? AND lease_expires_at IS NOT NULL AND ` + normalizedQueueExpiry("lease_expires_at") + ` <= ?))
  ` + rootFilter + `
  AND EXISTS (
      SELECT 1 FROM tasks t
      WHERE t.id = task_queue.task_id
        AND t.status NOT IN (` + allow + `)
        AND t.status NOT IN (` + skip + `)
  )`
	// An empty poll must not reserve a writer just to discover that there is
	// nothing to reap. The subsequent UPDATE rechecks this same predicate.
	var candidate string
	err := l.db.QueryRowContext(ctx, `SELECT id FROM task_queue WHERE `+predicate+` LIMIT 1`, args...).Scan(&candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find queue rows outside work states: %w", err)
	}
	args = append([]any{queueStatusFailed}, args...)
	rows, err := l.db.QueryContext(ctx, `UPDATE task_queue SET status=?,terminal_at=datetime('now'),lease_expires_at=NULL WHERE `+predicate+`
 RETURNING id,COALESCE(CAST(lease_generation AS TEXT),''),task_id,(SELECT t.status FROM tasks t WHERE t.id=task_queue.task_id)`, args...)
	if err != nil {
		return fmt.Errorf("reap queue rows outside work states: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var reaped []reapedRow
	for rows.Next() {
		var r reapedRow
		var id, generation string
		if err := rows.Scan(&id, &generation, &r.taskID, &r.taskStatus); err != nil {
			return fmt.Errorf("reap queue rows outside work states: %w", err)
		}
		r.leaseID = worker.LeaseID(executor.LeaseRef{Token: id, Generation: generation})
		reaped = append(reaped, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reap queue rows outside work states: %w", err)
	}

	for _, r := range reaped {
		l.logger.Warn("refused to lease a queue row whose task is no longer in a work state",
			"reason", leaseRefusedReasonNotInWorkState,
			"task_id", r.taskID,
			"task_status", r.taskStatus,
			"lease_id", r.leaseID,
		)
	}
	return nil
}

// Persist expiry custody even if this poll cannot allocate anything afterwards.
// Rolling back an empty poll must never undo the only record of an expired tree.
func (l *SQLiteTaskLeaser) preserveExpiredProcessDebt(ctx context.Context) error {
	var candidate int
	err := l.db.QueryRowContext(ctx, `SELECT 1 FROM task_queue q WHERE status='leased' AND external_effect_recovery_grant IS NULL AND process_drain_hold_required=1 AND lease_expires_at IS NOT NULL AND `+normalizedQueueExpiry("lease_expires_at")+`<=? AND NOT EXISTS(SELECT 1 FROM worker_process_holds h WHERE h.queue_id=q.id AND h.run_id=q.run_id AND h.run_attempt=q.run_attempt AND h.lease_generation=q.lease_generation) LIMIT 1`, timefmt.Format(l.now().UTC())).Scan(&candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		now := l.now().UTC()
		rows, err := tx.QueryContext(ctx, `SELECT id FROM task_queue WHERE status='leased' AND external_effect_recovery_grant IS NULL AND process_drain_hold_required=1 AND lease_expires_at IS NOT NULL AND `+normalizedQueueExpiry("lease_expires_at")+`<=?`, timefmt.Format(now))
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err = preserveUnknownGrantDebt(ctx, tx, id, now); err != nil {
				return err
			}
		}
		return nil
	})
}
