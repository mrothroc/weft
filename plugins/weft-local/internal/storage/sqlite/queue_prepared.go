package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// LeaseCommitUnknownError means preparation succeeded but commit was not
// acknowledged. The returned record identifies the provisional grant.
type LeaseCommitUnknownError struct{ Err error }

func (e *LeaseCommitUnknownError) Error() string { return "lease commit outcome unknown" }
func (e *LeaseCommitUnknownError) Unwrap() error { return e.Err }

// LeaseTaskPrepared joins preparation to the grant transaction. The supplied
// store must be the leaser's local store. prepare must use only its scoped store;
// it must not publish execution or perform external effects before commit.
func (l *SQLiteTaskLeaser) LeaseTaskPrepared(ctx context.Context, store storage.Store, prepare func(context.Context, storage.Store, *QueueLeaseRecord) error) (*QueueLeaseRecord, error) {
	if store == nil || prepare == nil {
		return nil, errors.New("prepared lease requires store and preparation")
	}
	return l.acquirePrepared(ctx, store, prepare)
}

func (l *SQLiteTaskLeaser) acquirePrepared(ctx context.Context, store storage.Store, prepare func(context.Context, storage.Store, *QueueLeaseRecord) error, recovery ...storage.SchedulerDispatchRelease) (*QueueLeaseRecord, error) {
	return l.acquirePreparedVersion(ctx, store, prepare, 1, recovery...)
}

// LeaseTaskPreparedVersion fixes this acquisition's negotiated representation in
// the same transaction as its grant, before preparation can capture the binding.
func (l *SQLiteTaskLeaser) LeaseTaskPreparedVersion(ctx context.Context, store storage.Store, version int, prepare func(context.Context, storage.Store, *QueueLeaseRecord) error, recovery ...storage.SchedulerDispatchRelease) (*QueueLeaseRecord, error) {
	if version != 1 && version != 2 {
		return nil, errors.New("unsupported worker run contract")
	}
	if store == nil || prepare == nil || len(recovery) > 1 {
		return nil, errors.New("prepared lease requires store and preparation")
	}
	return l.acquirePreparedVersion(ctx, store, prepare, version, recovery...)
}
func (l *SQLiteTaskLeaser) acquirePreparedVersion(ctx context.Context, store storage.Store, prepare func(context.Context, storage.Store, *QueueLeaseRecord) error, version int, recovery ...storage.SchedulerDispatchRelease) (*QueueLeaseRecord, error) {
	if len(l.engines) == 0 {
		l.emptyEnginesLog.Do(func() {
			l.logger.InfoContext(ctx, "worker has no registered engines; acquisition disabled", "reason", "worker_engines_empty", "worker_id", l.workerID)
		})
		return nil, ErrQueueEmpty
	}
	rootFilter, rootArgs := leaseRootAdmission(l.queueRoot)
	if rootFilter != "" {
		rootFilter = "AND " + rootFilter
	}
	if err := l.sweepExpiredEffects(ctx, "1 "+rootFilter, rootArgs, true); err != nil {
		return nil, err
	}
	if err := l.reapQueueRowsOutsideWorkStates(ctx, rootFilter, rootArgs); err != nil {
		return nil, err
	}
	if err := l.preserveExpiredProcessDebt(ctx); err != nil {
		return nil, err
	}
	// A hint avoids reserving the writer on idle polls; only the transaction's
	// selection and UPDATE can grant authority.
	if _, err := l.selectAdmission(ctx, l.db, l.now().UTC(), rootFilter, rootArgs); err != nil {
		return nil, err
	}
	var rec *QueueLeaseRecord
	prepared := false
	err := l.withAcquisitionTx(ctx, store, func(tx *sql.Tx, scoped storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		now := l.now().UTC()
		if len(recovery) == 1 && recovery[0] != nil {
			selected, e := l.selectAdmission(ctx, tx, now, rootFilter, rootArgs)
			if e != nil {
				return e
			}
			var run string
			if e = tx.QueryRowContext(ctx, "SELECT run_id FROM task_queue WHERE id=?", selected).Scan(&run); e != nil {
				return e
			}
			admitted, ok := scoped.(storage.SchedulerPoolRecoveryStore)
			if !ok {
				return errors.New("scheduler recovery requires native transaction")
			}
			if e = admitted.RecoverSchedulerPoolRun(ctx, run, l.now, recovery[0]); e != nil {
				return e
			}
		}
		var err error
		rec, err = l.grantAdmission(ctx, tx, now, now.Add(l.leaseDuration), rootFilter, rootArgs, version)
		if err != nil {
			return err
		}
		if prepare != nil {
			if err = prepare(ctx, scoped, rec); err != nil {
				return err
			}
		}
		prepared = true
		return nil
	})
	if err != nil {
		if prepared {
			return rec, &LeaseCommitUnknownError{Err: err}
		}
		return nil, err
	}
	l.trackGrant(rec.Run.Lease)
	return rec, nil
}

func (l *SQLiteTaskLeaser) withAcquisitionTx(ctx context.Context, store storage.Store, fn func(*sql.Tx, storage.Store) error) error {
	if store != nil {
		return ownTxOn(ctx, store, func(scoped storage.Store) error {
			tx, ok := scoped.(*txStore)
			if !ok {
				return errors.New("prepared lease requires local transaction")
			}
			return fn(tx.tx, scoped)
		})
	}
	tx, err := beginStoreTx(ctx, l.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // Cleanup only; an unacknowledged Commit remains unknown.
	if err = fn(tx.Tx, nil); err != nil {
		return err
	}
	return leaseCommitError(ctx, tx.Commit())
}

func (l *SQLiteTaskLeaser) trackGrant(ref executor.LeaseRef) {
	l.mu.Lock()
	l.activeRows[ref.Token] = ref.Generation
	l.mu.Unlock()
}

// ResolvePreparedLease checks the exact provisional Run and reference after an
// unacknowledged commit. It allocates nothing. A live result may be delivered as
// that same grant; a definite loss permits discarding the undelivered result.
func (l *SQLiteTaskLeaser) ResolvePreparedLease(ctx context.Context, rec *QueueLeaseRecord) (executor.LeaseLossReason, error) {
	return l.resolvePreparedLease(ctx, rec, false)
}

// ResolveUnpublishedPreparedLease is for the provider's own pending response.
// Only that caller knows that the grant was never visible to an engine.
func (l *SQLiteTaskLeaser) ResolveUnpublishedPreparedLease(ctx context.Context, rec *QueueLeaseRecord) (executor.LeaseLossReason, error) {
	return l.resolvePreparedLease(ctx, rec, true)
}

func (l *SQLiteTaskLeaser) resolvePreparedLease(ctx context.Context, rec *QueueLeaseRecord, unpublished bool) (executor.LeaseLossReason, error) {
	ctx = executor.WithLeaseBinding(ctx, executor.LeaseBinding{Run: rec.Run, TaskID: rec.TaskID, Lease: rec.Run.Lease})
	// A failed driver COMMIT may leave its connection inside a transaction.
	// Beginning a fresh transaction before reading prevents treating that
	// connection's uncommitted state as a confirmed grant.
	var reason executor.LeaseLossReason
	err := l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		var err error
		reason, err = l.checkLeaseRefSQL(ctx, rec.Run.Lease, tx)
		if err != nil || !unpublished || (reason != executor.LeaseLossExpired && reason != executor.LeaseLossRenewalRefused) {
			return err
		}
		generation, err := parseLeaseGeneration(rec.Run.Lease)
		if err != nil {
			return err
		}
		if reason == executor.LeaseLossRenewalRefused {
			proven, err := l.verifyRetiredUnpublishedGrant(ctx, tx, rec, generation)
			if proven && err == nil {
				reason = executor.LeaseLossExpired
			}
			return err
		}
		predicate, args := leaseExpiredPredicate(rec.Run.Lease, generation, l.now().UTC())
		predicate, args = appendRunAuthority(ctx, rec.Run.Lease, predicate+" AND leased_by=? AND task_id=?", append(args, l.workerID, rec.TaskID))
		_, err = tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='pre_entry_verified'
			WHERE external_effect_recovery_state='evidence_required' AND `+predicate, args...)
		return err
	})
	if err == nil && reason == "" {
		l.trackGrant(rec.Run.Lease)
	}
	return reason, err
}
