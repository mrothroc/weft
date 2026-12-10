package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// CompletionLock identifies the acquisition, independently of worker reuse.
type CompletionLock struct {
	TaskID, LockerID, QueueID string
	Generation                int64
	Root                      string
}
type LegacyCompletionLockError struct{ TaskID, Holder string }

func (e *LegacyCompletionLockError) Error() string {
	return fmt.Sprintf("task %q has legacy completion lock held by %q: %v", e.TaskID, e.Holder, model.ErrConflict)
}
func (e *LegacyCompletionLockError) Unwrap() error { return model.ErrConflict }

type CompletionLockHeadroomError struct {
	Holding    CompletionLock
	Status     string
	Increments int
}

// leaseID is the holding lease's public fingerprint. QueueID is the weft-local
// lease token, a bearer that diagnostics never format.
func (c CompletionLock) leaseID() string {
	return worker.LeaseID(executor.LeaseRef{Token: c.QueueID, Generation: fmt.Sprint(c.Generation)})
}

func (e *CompletionLockHeadroomError) Error() string {
	return fmt.Sprintf("completion-lock generation exhausted: task=%q holder=%q lease=%q generation=%d status=%q requires %d increments; stop every project weft process and request coordinated maintenance; bound locks cannot use legacy unlock", e.Holding.TaskID, e.Holding.LockerID, e.Holding.leaseID(), e.Holding.Generation, e.Status, e.Increments)
}
func (e *CompletionLockHeadroomError) Unwrap() error { return model.ErrConflict }
func completionTransactionStore(store storage.TaskStore) (*txStore, error) {
	// Read-instrumenting decorators still delegate SQL to the same transaction.
	if delegate, ok := store.(interface{ CompletionLockTransaction() storage.Store }); ok {
		store = delegate.CompletionLockTransaction()
	}

	t, ok := store.(*txStore)
	if !ok {
		return nil, errors.New("completion lock requires transaction")
	}
	return t, nil
}
func completionSQL(store storage.TaskStore) (queueSQL, error) {
	t, err := completionTransactionStore(store)
	if err != nil {
		return nil, err
	}
	return t.tx, nil
}
func CompletionLockProjectRoot(store storage.TaskStore) (string, error) {
	t, err := completionTransactionStore(store)
	if err != nil {
		return "", err
	}
	return t.projectRoot, nil
}

func ReadCompletionLock(ctx context.Context, store storage.TaskStore, taskID string) (*CompletionLock, error) {
	q, err := completionSQL(store)
	if err != nil {
		return nil, err
	}
	return readCompletionLock(ctx, q, taskID)
}
func readCompletionLock(ctx context.Context, q queueSQL, taskID string) (*CompletionLock, error) {
	r := &CompletionLock{TaskID: taskID}
	err := q.QueryRowContext(ctx, `SELECT locker_id,queue_id,lease_generation,lease_root FROM task_completion_locks WHERE task_id=?`, taskID).Scan(&r.LockerID, &r.QueueID, &r.Generation, &r.Root)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.LockerID == "" || r.QueueID == "" || r.Generation <= 0 {
		return nil, completionConflict("invalid holding acquisition record")
	}
	return r, nil
}
func CompletionLockFor(taskID, locker, root string, ref executor.LeaseRef) (CompletionLock, error) {
	g, err := parseLeaseGeneration(ref)
	return CompletionLock{taskID, locker, ref.Token, g, root}, err
}
func completionConflict(message string) error {
	return fmt.Errorf("%s: %w", message, model.ErrConflict)
}

// PrepareCompletionLock runs after the caller has reserved the SQLite writer.
// It revokes the exact dead generation before replacing any holding record.
func (l *SQLiteTaskLeaser) PrepareCompletionLock(ctx context.Context, store storage.TaskStore, want CompletionLock) (string, error) {
	scoped, err := completionTransactionStore(store)
	if err != nil {
		return "", err
	}
	q := scoped.tx
	if err := refuseLegacyPoolLock(ctx, q, want.TaskID); err != nil {
		return "", err
	}
	ref := executor.LeaseRef{Token: want.QueueID, Generation: fmt.Sprint(want.Generation)}
	now := l.now().UTC()
	predicate, args := leaseAuthorityPredicate(ref, want.Generation, l.workerID, l.queueRoot, now)
	var taskID string
	if err := q.QueryRowContext(ctx, `SELECT task_id FROM task_queue WHERE `+predicate, args...).Scan(&taskID); err != nil || taskID != want.TaskID {
		return "", completionConflict("contender no longer owns a live acquisition")
	}
	task, err := store.GetTask(ctx, want.TaskID)
	if err != nil {
		return "", err
	}
	old, err := readCompletionLock(ctx, q, want.TaskID)
	if err != nil {
		return "", err
	}
	if held, e := processTaskHeld(ctx, q, want.TaskID); e != nil {
		return "", e
	} else if held {
		return "", completionConflict("process drain remains unproven")
	}
	if old == nil {
		if task.LockedBy != "" {
			return "", &LegacyCompletionLockError{want.TaskID, task.LockedBy}
		}
		return "", nil
	}
	if task.LockedBy != old.LockerID {
		return "", completionConflict("incoherent completion lock")
	}
	if *old == want {
		return "", nil
	}
	predicate, args = leaseLivenessPredicate(executor.LeaseRef{Token: old.QueueID}, old.Generation, storage.CanonicalQueueRoot(old.Root), now)
	var live int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE `+predicate, args...).Scan(&live); err != nil {
		return "", err
	}
	if live != 0 {
		return "", completionConflict("completion lock belongs to a live acquisition")
	}
	var status, holderTask, effectState string
	var generation int64
	var expiry sql.NullString
	var rawExpiry string
	err = q.QueryRowContext(ctx, `SELECT task_id,status,lease_generation,external_effect_recovery_state,COALESCE(lease_expires_at,''),`+
		normalizedQueueExpiry("lease_expires_at")+` FROM task_queue WHERE id=?`, old.QueueID).
		Scan(&holderTask, &status, &generation, &effectState, &rawExpiry, &expiry)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		if holderTask != want.TaskID || generation < old.Generation {
			return "", completionConflict("invalid holding acquisition")
		}
		if generation == old.Generation {
			if status != "completed" && status != "failed" && status != "pending" && status != "leased" {
				return "", completionConflict("unknown holding queue status")
			}
			if status == "leased" && !expiry.Valid {
				return "", completionConflict("unreadable holding expiry")
			}
			limit := int64(math.MaxInt64 - 1)
			increments := 2
			if status == "completed" || status == "failed" {
				limit = math.MaxInt64
				increments = 1
			}
			if generation >= limit {
				return "", &CompletionLockHeadroomError{*old, status, increments}
			}
			if status == queueStatusLeased && effectState == "evidence_required" {
				// The allocation poll resumes classification under the record
				// lock. Capture the real grant before replacing its generation.
				ref := executor.LeaseRef{Token: old.QueueID, Generation: fmt.Sprint(old.Generation)}
				retired, err := l.retireEffectGrantInTx(ctx, q, ref, old.Generation, rawExpiry, "", nil)
				if err != nil {
					return "", err
				}
				if !retired {
					return "", completionConflict("effect retirement not confirmed")
				}
			} else {
				generationSet, generationGuard, generationArgs := leaseGenerationAdvance("lease_generation", limit)
				fenceArgs := append([]any{old.QueueID, want.TaskID, old.Generation}, generationArgs...)
				var bumped int64
				err = q.QueryRowContext(ctx, `UPDATE task_queue SET `+generationSet+` WHERE id=? AND task_id=? AND lease_generation=? AND `+generationGuard+` RETURNING lease_generation`, fenceArgs...).Scan(&bumped)
				if err != nil {
					return "", err
				}
				if bumped != old.Generation+1 {
					return "", completionConflict("generation fence not confirmed")
				}
			}
		}
	}
	// The task hold gate ran under this writer before retirement. A hold
	// created here protects the old grant without undoing the handoff to an
	// already-issued successor.
	if err := deleteExactCompletionLock(ctx, q, *old); err != nil {
		return "", err
	}
	empty := ""
	if _, err := store.UpdateTask(ctx, want.TaskID, model.UpdateTaskData{LockedBy: &empty, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
		return "", err
	}
	return old.LockerID, nil
}
func RecordCompletionLock(ctx context.Context, store storage.TaskStore, want CompletionLock) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO task_completion_locks(task_id,locker_id,queue_id,lease_generation,lease_root) VALUES(?,?,?,?,?) ON CONFLICT(task_id) DO NOTHING`, want.TaskID, want.LockerID, want.QueueID, want.Generation, want.Root)
	if err != nil {
		return err
	}
	r, err := readCompletionLock(ctx, q, want.TaskID)
	if err != nil {
		return err
	}
	if r == nil || *r != want {
		return completionConflict("holding record changed during admission")
	}
	return nil
}
func RetireCompletionLock(ctx context.Context, store storage.TaskStore, want CompletionLock) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	// No retirement authority, including the audited discard, may retire a lock
	// the core pool owns; the core releases it by exact receipt.
	if err := refuseLegacyPoolLock(ctx, q, want.TaskID); err != nil {
		return err
	}
	if held, e := processTaskHeld(ctx, q, want.TaskID); e != nil {
		return e
	} else if held && !processHoldReleaseLockAuthorized(ctx, q, want) && !tmpdirDiscardLockAuthorized(ctx, q, want) {
		return completionConflict("process drain remains unproven")
	}
	return deleteExactCompletionLock(ctx, q, want)
}

func deleteExactCompletionLock(ctx context.Context, q queueSQL, want CompletionLock) error {
	result, err := q.ExecContext(ctx, `DELETE FROM task_completion_locks WHERE task_id=? AND locker_id=? AND queue_id=? AND lease_generation=? AND lease_root=?`, want.TaskID, want.LockerID, want.QueueID, want.Generation, want.Root)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return completionConflict("holding record changed before retirement")
	}
	return nil
}

// ClearCompletionLock checks durable identity even when the capture is not held.
func ClearCompletionLock(ctx context.Context, store storage.TaskStore, want CompletionLock, held, terminal bool) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	if err := refuseLegacyPoolLock(ctx, q, want.TaskID); err != nil {
		return err
	}
	task, err := store.GetTask(ctx, want.TaskID)
	if err != nil {
		return err
	}
	record, err := ReadCompletionLock(ctx, store, want.TaskID)
	if err != nil {
		return err
	}
	if record == nil {
		if task.LockedBy == "" {
			return nil
		}
		return &LegacyCompletionLockError{want.TaskID, task.LockedBy}
	}
	if *record != want || task.LockedBy != want.LockerID {
		return completionConflict("completion lock belongs to a different acquisition")
	}
	if !held {
		if terminal {
			return nil
		}
		return completionConflict("unlock requires acquired lock receipt")
	}
	if err := RetireCompletionLock(ctx, store, want); err != nil {
		return err
	}
	empty := ""
	_, err = store.UpdateTask(ctx, want.TaskID, model.UpdateTaskData{LockedBy: &empty, ExpectedUpdatedAt: &task.UpdatedAt})
	return err
}
func CompletionLockDatabasePath(ctx context.Context, store storage.TaskStore) (string, error) {
	q, err := completionSQL(store)
	if err != nil {
		return "", err
	}
	var seq int
	var name, path string
	err = q.QueryRowContext(ctx, `SELECT seq,name,file FROM pragma_database_list WHERE name='main'`).Scan(&seq, &name, &path)
	return path, err
}
func ClearLegacyCompletionLock(ctx context.Context, store storage.TaskStore, taskID, holder string, updated time.Time) error {
	t, err := completionTransactionStore(store)
	if err != nil {
		return err
	}
	next := time.Now().UTC()
	if !next.After(updated) {
		next = updated.Add(time.Nanosecond)
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE tasks SET locked_by='',updated_at=? WHERE id=? AND locked_by=? AND updated_at=? AND NOT EXISTS(SELECT 1 FROM task_completion_locks WHERE task_id=?) AND `+poolTaskExclusiveSQL("tasks.id"), timefmt.Format(next), taskID, holder, timefmt.Format(updated), taskID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return completionConflict("legacy lock holder, OCC or record absence changed")
	}
	task, err := t.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	t.maybeExport("tasks", task.ID, task)
	return nil
}
func (l *SQLiteTaskLeaser) RebindLeaseWithCompletionLock(ctx context.Context, ref executor.LeaseRef, executionID string) (worker.LeaseRenewal, ResumeLeaseBinding, bool, error) {
	held := false
	ack, binding, err := l.rebindLease(ctx, ref, executionID, func(tx *sql.Tx, taskID string) error {
		if held, err := processTaskHeld(ctx, tx, taskID); err != nil {
			return err
		} else if held {
			return storage.ErrProcessHoldFence
		}
		record, err := readCompletionLock(ctx, tx, taskID)
		if err != nil {
			return err
		}
		want, err := CompletionLockFor(taskID, l.workerID, l.projectRoot, ref)
		if err != nil {
			return err
		}
		var locker string
		if err := tx.QueryRowContext(ctx, `SELECT locked_by FROM tasks WHERE id=?`, taskID).Scan(&locker); err != nil {
			if errors.Is(err, sql.ErrNoRows) && record == nil {
				return nil
			}
			return err
		}
		held = record != nil && *record == want && locker == want.LockerID
		return nil
	})
	if err != nil {
		held = false
	}
	return ack, binding, held, err
}
