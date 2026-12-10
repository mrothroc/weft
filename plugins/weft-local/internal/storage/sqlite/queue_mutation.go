package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type leaseTransactionKey struct{}
type leaseTransaction struct {
	tx    *sql.Tx
	now   time.Time
	store *txStore
}

// WithLeaseMutation reserves the SQLite writer and checks the captured grant
// in that transaction before any task, audit or queue effect. Terminal mode
// is only for an operation whose exact execution receipt was authenticated.
func (l *SQLiteTaskLeaser) WithLeaseMutation(ctx context.Context, store storage.Store, terminal bool, fn func(context.Context, storage.Store) error) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return l.leaseRefusal(ctx, executor.LeaseRef{}, executor.LeaseLossRenewalUnavailable, errors.New("mutation requires bound execution"))
	}
	generation, err := parseLeaseGeneration(binding.Lease)
	if err != nil {
		return l.leaseRefusal(ctx, binding.Lease, executor.LeaseLossRenewalRefused, err)
	}
	var operationErr error
	err = ownTxOn(ctx, store, func(store storage.Store) error {
		scoped, ok := store.(*txStore)
		if !ok {
			return errors.New("lease mutation requires local transaction")
		}
		if err := reserveLeaseWriter(ctx, scoped.tx); err != nil {
			return err
		}
		now := l.now().UTC()
		predicate, args := boundLeaseAuthorityPredicate(ctx, binding.Lease, generation, l.workerID, l.queueRoot, now)
		if terminal {
			// A terminal receipt is not active authority and never permits renewal.
			predicate = `id=? AND lease_generation=? AND leased_by=? AND status IN ('completed','failed')`
			args = []any{binding.Lease.Token, generation, l.workerID}
			rootFilter, rootArgs := leaseRootAdmission(l.queueRoot)
			if rootFilter != "" {
				predicate += " AND " + rootFilter
				args = append(args, rootArgs...)
			}
			predicate, args = appendRunAuthority(ctx, binding.Lease, predicate, args)
		}
		var taskID string
		err := scoped.tx.QueryRowContext(ctx, `UPDATE task_queue SET lease_expires_at=lease_expires_at WHERE `+predicate+` RETURNING task_id`, args...).Scan(&taskID)
		if err != nil || taskID != binding.TaskID {
			reason, checkErr := l.checkLeaseRefSQL(ctx, binding.Lease, scoped.tx)
			if attempt := mutationAttemptFromContext(ctx); attempt != nil {
				attempt.fenceCause = errors.Join(err, checkErr)
				attempt.fenceRefused = reason != "" || err == nil || errors.Is(err, sql.ErrNoRows)
			}
			if checkErr != nil {
				reason = executor.LeaseLossRenewalUnavailable
			} else if reason == "" {
				reason = executor.LeaseLossRenewalRefused
			}
			return l.leaseRefusal(ctx, binding.Lease, reason, errors.Join(err, checkErr))
		}
		operationErr = fn(context.WithValue(ctx, leaseTransactionKey{}, leaseTransaction{tx: scoped.tx, now: now, store: scoped}), store)
		return operationErr
	})
	if err == nil || operationErr != nil {
		return err
	}
	var loss *executor.LeaseLostError
	if errors.As(err, &loss) {
		return err
	}
	return l.leaseRefusal(ctx, binding.Lease, executor.LeaseLossRenewalUnavailable, err)
}

func (l *SQLiteTaskLeaser) mutationSQL(ctx context.Context) queueSQL {
	if tx, ok := ctx.Value(leaseTransactionKey{}).(leaseTransaction); ok {
		return tx.tx
	}
	return l.db
}

// AcknowledgeGrant records admission in the original exact-grant writer.
func (l *SQLiteTaskLeaser) AcknowledgeGrant(ctx context.Context) error {
	scope, scoped := ctx.Value(leaseTransactionKey{}).(leaseTransaction)
	binding, bound := executor.LeaseBindingFromContext(ctx)
	if !scoped || !bound || (binding.TaskID != "" && binding.ExecutionID == "") {
		return errors.New("grant acknowledgement requires a bound lease mutation")
	}
	if binding.TaskID == "" {
		return nil
	}
	generation, err := parseLeaseGeneration(binding.Lease)
	if err != nil {
		return err
	}
	predicate, args := boundLeaseAuthorityPredicate(ctx, binding.Lease, generation, l.workerID, l.queueRoot, scope.now)
	var taskID string
	err = scope.tx.QueryRowContext(ctx, `UPDATE task_queue SET grant_acknowledgement_state='acknowledged'
		WHERE `+predicate+` AND task_id=? RETURNING task_id`, append(args, binding.TaskID)...).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return l.leaseRefusal(ctx, binding.Lease, executor.LeaseLossRenewalRefused, err)
	}
	return err
}

type queueSQL interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// AfterCommit buffers external notifications until the surrounding write commits.
func AfterCommit(store storage.Store, fn func()) bool {
	t, ok := store.(*txStore)
	if !ok {
		return false
	}
	t.postCommit = append(t.postCommit, fn)
	return true
}

// IsTransaction identifies the local ambient transaction without permitting nesting.
func IsTransaction(store storage.Store) bool { _, ok := store.(*txStore); return ok }

func (l *SQLiteTaskLeaser) mutationNow(ctx context.Context) time.Time {
	if scope, ok := ctx.Value(leaseTransactionKey{}).(leaseTransaction); ok {
		return scope.now
	}
	return l.now().UTC()
}

// reserveLeaseWriter must be the transaction's first SQL statement. Even with
// no matching rows, this UPDATE reserves SQLite's writer before the lease clock
// is sampled, without pinning a read snapshot that could fail its WAL upgrade.
// Reservation is not authority: callers must still execute the shared predicate.
func reserveLeaseWriter(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE task_queue SET id=id WHERE 0`)
	return err
}
