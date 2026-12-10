package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
)

// ConfigureLeaseClock installs an instance-local clock and finite TTL before
// use. Production constructors install the real UTC clock and default TTL.
func (l *SQLiteTaskLeaser) ConfigureLeaseClock(ttl time.Duration, now func() time.Time) error {
	if ttl <= 0 || now == nil {
		return errors.New("lease configuration requires finite positive TTL and clock")
	}
	l.leaseDuration, l.now = ttl, now
	return nil
}

func parseLeaseGeneration(ref executor.LeaseRef) (int64, error) {
	n, err := strconv.ParseInt(ref.Generation, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != ref.Generation || ref.Token == "" {
		return 0, errors.New("invalid acquisition reference")
	}
	return n, nil
}

func (l *SQLiteTaskLeaser) leaseRefusal(ctx context.Context, ref executor.LeaseRef, reason executor.LeaseLossReason, err error) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: ref, Reason: reason}, Err: err}
}

// renewalCommitHook is configured only by tests.
var renewalCommitHook atomic.Pointer[func(context.Context, *sql.DB)]

// RenewLease reanchors, never accumulates, expiry for one currently held grant.
// It is safe for the owner to call again before allocation at the same instant.
func (l *SQLiteTaskLeaser) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	generation, err := parseLeaseGeneration(ref)
	if err != nil {
		// Legacy diagnosis precedes malformed-reference refusal, but a valid
		// renewal never needs a diagnostic read before its guarded UPDATE.
		_, checkErr := l.CheckLeaseRef(ctx, ref)
		if checkErr != nil {
			return worker.LeaseRenewal{}, l.renewalCheckFailure(ctx, ref, checkErr)
		}
		return worker.LeaseRenewal{}, l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, err)
	}
	// All transaction boundaries belong to the existing neutral renewal_update
	// retry phase. Storage diagnostics retain the more specific boundary without
	// extending the host's closed retry-phase contract.
	tx, err := beginStoreTx(ctx, l.db, nil)
	if err != nil {
		return worker.LeaseRenewal{}, l.renewalStoreFailure(ctx, ref, "renewal_update", l.queueStorageFailure("renewal_begin", err))
	}
	defer func() { _ = tx.Rollback() }()
	if err := reserveLeaseWriter(ctx, tx.Tx); err != nil {
		return worker.LeaseRenewal{}, l.renewalStoreFailure(ctx, ref, "renewal_update", l.queueStorageFailure("renewal_reserve", err))
	}
	now := l.now().UTC()
	expiry := now.Add(l.leaseDuration)
	var stored string
	predicate, args := boundLeaseAuthorityPredicate(ctx, ref, generation, l.workerID, l.queueRoot, now)
	args = append([]any{timefmt.Format(expiry)}, args...)
	err = tx.QueryRowContext(ctx, `UPDATE task_queue SET lease_expires_at=? WHERE `+predicate+` RETURNING lease_expires_at`, args...).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		reason, checkErr := l.checkLeaseRefSQL(ctx, ref, tx)
		if checkErr != nil {
			return worker.LeaseRenewal{}, l.renewalCheckFailure(ctx, ref, checkErr)
		}
		if reason == "" {
			reason = executor.LeaseLossRenewalRefused
		}
		return worker.LeaseRenewal{}, l.leaseRefusal(ctx, ref, reason, nil)
	}
	if err != nil {
		return worker.LeaseRenewal{}, l.renewalStoreFailure(ctx, ref, "renewal_update", l.queueStorageFailure("renewal_update", err))
	}
	if hook := renewalCommitHook.Load(); hook != nil {
		(*hook)(ctx, l.db)
	}
	if err := leaseCommitError(ctx, tx.Commit()); err != nil {
		return worker.LeaseRenewal{}, l.renewalStoreFailure(ctx, ref, "renewal_update", l.queueStorageFailure("renewal_commit", err))
	}
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: expiry}, nil
}

// DeclineLease compensates a refused admission for the exact active grant.
// An existing hold or durable launch evidence cannot be cleared by a decline.
func (l *SQLiteTaskLeaser) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	generation, err := parseLeaseGeneration(ref)
	if err != nil {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, err)
	}
	tx, err := beginStoreTx(ctx, l.db, nil)
	if err != nil {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalUnavailable, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := reserveLeaseWriter(ctx, tx.Tx); err != nil {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalUnavailable, err)
	}
	now := l.now().UTC()
	predicate, args := boundLeaseAuthorityPredicate(ctx, ref, generation, l.workerID, l.queueRoot, now)
	args = append([]any{timefmt.Format(now)}, args...)
	result, err := tx.ExecContext(ctx, `UPDATE task_queue SET lease_expires_at=?,
		external_effect_recovery_state=CASE WHEN external_effect_recovery_state='evidence_required'
		AND grant_acknowledgement_state='unacknowledged'
		AND NOT EXISTS (SELECT 1 FROM worker_process_launches p WHERE p.queue_id=task_queue.id
			AND p.lease_generation=task_queue.lease_generation)
		THEN 'pre_entry_verified' ELSE external_effect_recovery_state END WHERE `+predicate, args...)
	if err != nil {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalUnavailable, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		reason, checkErr := l.checkLeaseRefSQL(ctx, ref, tx)
		if checkErr != nil {
			return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalUnavailable, checkErr)
		}
		if reason == "" {
			reason = executor.LeaseLossRenewalRefused
		}
		return l.leaseRefusal(ctx, ref, reason, nil)
	}
	if err := leaseCommitError(ctx, tx.Commit()); err != nil {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalUnavailable, err)
	}
	l.mu.Lock()
	if l.activeRows[ref.Token] == ref.Generation {
		delete(l.activeRows, ref.Token)
	}
	l.mu.Unlock()
	return nil
}

// CheckLeaseRef evaluates the complete reference for pruning or mutation
// preflight. A caller still needs a same-transaction guard before writing.
func (l *SQLiteTaskLeaser) CheckLeaseRef(ctx context.Context, ref executor.LeaseRef) (executor.LeaseLossReason, error) {
	return l.checkLeaseRefSQL(ctx, ref, l.db)
}
func (l *SQLiteTaskLeaser) checkLeaseRefSQL(ctx context.Context, ref executor.LeaseRef, q queueSQL) (executor.LeaseLossReason, error) {
	generation, parseErr := parseLeaseGeneration(ref)
	var status, owner, taskID string
	// Legacy diagnosis must precede generation conversion as well as reference
	// parsing. Historical rows remain inspectable even without usable authority.
	var generationText sql.NullString
	var valid, authorized, legacy int
	now := l.now().UTC()
	predicate, args := boundLeaseAuthorityPredicate(ctx, ref, generation, l.workerID, l.queueRoot, now)
	rootPredicate, rootArgs := leaseRootAdmission(l.queueRoot)
	if rootPredicate == "" {
		rootPredicate = "1"
	}
	args = append(args, timefmt.Format(now))
	args = append(args, rootArgs...)
	args = append(args, ref.Token)
	err := q.QueryRowContext(ctx, `SELECT status,COALESCE(leased_by,''),lease_generation,COALESCE(task_id,''),
 CASE WHEN `+predicate+` THEN 1 ELSE 0 END,
 CASE WHEN `+normalizedQueueExpiry("lease_expires_at")+` > ? THEN 1 ELSE 0 END,
 CASE WHEN `+rootPredicate+` AND NOT (`+admissionShapePredicate("")+`) THEN 1 ELSE 0 END
 FROM task_queue WHERE id=?`, args...).Scan(&status, &owner, &generationText, &taskID, &authorized, &valid, &legacy)
	if errors.Is(err, sql.ErrNoRows) {
		if parseErr != nil {
			return executor.LeaseLossRenewalRefused, nil
		}
		return executor.LeaseLossNotFound, nil
	}
	if err != nil {
		return "", l.queueStorageFailure("authority_read", err)
	}
	if legacy == 1 {
		return executor.LeaseLossRenewalRefused, newRunIdentityRequired(ref.Token, generationText.String, taskID)
	}
	if parseErr != nil {
		return executor.LeaseLossRenewalRefused, nil
	}
	storedGeneration, err := strconv.ParseInt(generationText.String, 10, 64)
	if err != nil {
		return "", l.queueStorageFailure("authority_read", err)
	}
	if authorized == 1 {
		return "", nil
	}
	// These branches classify a failed predicate; none can authorize the grant.
	// A scheduler cancel fences the queue generation atomically with its receipt
	// and closes the bound execution session. Preserve that exact disposition on
	// renewal, including after the task has subsequently changed state.
	if status == queueStatusFailed {
		var raw []byte
		e := q.QueryRowContext(ctx, `SELECT r.receipt
   FROM work_sessions w
   JOIN task_queue q ON q.id=? AND json_extract(w.metadata_json,'$.lease_queue_row_id')=q.id
    AND json_extract(w.metadata_json,'$.run_id')=q.run_id AND w.task_id=q.task_id
   JOIN dispatch_lifecycle_receipts r ON r.authority_kind='submission' AND r.run_id=q.run_id AND r.effect_kind='scheduler_cancel'
   WHERE w.status='cancelled' AND json_extract(w.metadata_json,'$.terminal_reason') IN ('cancelled','task_cancelled')
    AND json_extract(w.metadata_json,'$.lease_worker_id')=? AND json_extract(w.metadata_json,'$.lease_root')=?
    AND json_extract(w.metadata_json,'$.lease_generation')=?`,
			ref.Token, l.workerID, l.projectRoot, ref.Generation).Scan(&raw)
		if e == nil {
			receipt, decodeErr := daemonproto.DecodeSchedulerDispatchCancelResult(raw)
			if decodeErr != nil {
				return "", decodeErr
			}
			if receipt.Result == "applied" {
				return executor.LeaseLossCancelled, nil
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return "", l.queueStorageFailure("authority_read", e)
		}
	}
	if status != queueStatusLeased {
		return executor.LeaseLossNotFound, nil
	}
	if owner != l.workerID {
		return executor.LeaseLossOwnerMismatch, nil
	}
	if storedGeneration != generation {
		return executor.LeaseLossRenewalRefused, nil
	}
	if valid != 1 {
		return executor.LeaseLossExpired, nil
	}
	// Root admission or immutable run facts rejected the remaining authority.
	return executor.LeaseLossOwnerMismatch, nil
}
