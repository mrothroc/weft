package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type PoolRefusalError struct{ Code coord.PoolRefusalCode }

func (e *PoolRefusalError) Error() string { return string(e.Code) }
func (e *PoolRefusalError) Unwrap() error { return model.ErrConflict }

func refuseLegacyPoolLock(ctx context.Context, q queueSQL, task string) error {
	var adopted bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatch_pool_adoptions WHERE task_id=? AND phase='adopted')`, task).Scan(&adopted)
	if err == nil && adopted {
		return &PoolRefusalError{coord.OwnershipConflict}
	}
	return err
}

func poolGeneration(ref coord.PoolOperationRef) int64 {
	if ref.Grant == nil {
		return 0
	}
	return ref.Grant.Generation
}

func ReadPoolReceipt(ctx context.Context, store storage.Store, ref coord.PoolOperationRef) (coord.PoolReceipt, error) {
	q, err := completionSQL(store)
	if err != nil {
		return coord.PoolReceipt{}, err
	}
	var raw []byte
	err = q.QueryRowContext(ctx, `SELECT receipt FROM dispatch_pool_receipts
		WHERE operation_id=? OR (row_key=? AND generation=? AND slot=?)`,
		ref.OperationID, ref.RowKey, poolGeneration(ref), ref.Slot).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return coord.PoolReceipt{Ref: ref, Disposition: coord.Absent}, nil
	}
	if err != nil {
		return coord.PoolReceipt{}, err
	}
	return coord.DecodeReceipt(raw, ref, coord.MethodPoolTaskInspect)
}

func PutPoolReceipt(ctx context.Context, store storage.Store, receipt coord.PoolReceipt, undo []byte) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	r := receipt.Ref
	if _, err := coord.DecodeReceipt(raw, r, coord.MethodPoolTaskApply); err != nil {
		return err
	}
	var before any
	if undo != nil {
		before = string(undo)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO dispatch_pool_receipts
		(operation_id,row_key,generation,slot,kind,request_digest,disposition,receipt,undo)
		VALUES(?,?,?,?,?,?,?,?,?)`, r.OperationID, r.RowKey, poolGeneration(r), r.Slot,
		r.Kind, r.Digest, receipt.Disposition, string(raw), before)
	return err
}

func PoolProviderNamespace(ctx context.Context, store storage.Store) (namespace string, err error) {
	err = storage.ReadTx(ctx, store, func(tx storage.Store) error {
		q, err := completionSQL(tx)
		if err != nil {
			return err
		}
		namespace, err = queueDedupNamespace(ctx, q)
		return err
	})
	return
}

func AdoptPoolRun(ctx context.Context, store storage.Store, c coord.PoolCommand) (*coord.PoolResult, error) {
	t, err := completionTransactionStore(store)
	if err != nil {
		return nil, err
	}
	result, err := t.acceptDispatchOn(ctx, *c.Adopt, QueueTaskRecord{}, c.Ref.RowKey)
	return &coord.PoolResult{Adoption: &result}, err
}

func insertPoolAdoption(ctx context.Context, q queueSQL, row string, r daemonproto.DispatchLifecycleReceipt) error {
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT receipt FROM dispatch_lifecycle_receipts
		WHERE effect_id=? AND run_id=? AND effect_kind='acceptance' AND command_digest=? AND request_digest=?`,
		r.EffectID, r.Binding.RunID, r.CommandDigest, r.RequestDigest).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return &PoolRefusalError{coord.OwnershipConflict}
	}
	if err != nil {
		return err
	}
	saved, err := daemonproto.DecodeDispatchLifecycleReceipt(raw)
	if err != nil || saved.Binding != r.Binding || saved.EffectID != r.EffectID ||
		saved.CommandDigest != r.CommandDigest || saved.RequestDigest != r.RequestDigest {
		return &PoolRefusalError{coord.OwnershipConflict}
	}
	_, err = q.ExecContext(ctx, `INSERT INTO dispatch_pool_adoptions
		(row_key,task_id,run_id,acceptance_effect_id,phase) VALUES(?,?,?,?,'adopted')`,
		row, r.Binding.TaskID, r.Binding.RunID, r.EffectID)
	return err
}

func poolLockTuple(ref coord.PoolOperationRef) CompletionLock {
	return CompletionLock{ref.TaskRef, ref.Grant.WorkerID, ref.RowKey, ref.Grant.Generation, ref.Scope.ProjectRoot}
}

func poolReceiptByID(ctx context.Context, q queueSQL, id string) (coord.PoolReceipt, []byte, error) {
	var raw, undo []byte
	var receipt coord.PoolReceipt
	err := q.QueryRowContext(ctx, `SELECT receipt,undo FROM dispatch_pool_receipts WHERE operation_id=?`, id).Scan(&raw, &undo)
	if err == nil {
		err = json.Unmarshal(raw, &receipt)
	}
	return receipt, undo, err
}

func ReadPoolTask(ctx context.Context, store storage.Store, taskID string) (*coord.PoolTaskView, error) {
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	q, err := completionSQL(store)
	if err != nil {
		return nil, err
	}
	out := &coord.PoolTaskView{Revision: timefmt.Format(task.UpdatedAt)}
	var id sql.NullString
	err = q.QueryRowContext(ctx, `SELECT lock_operation_id FROM dispatch_pool_adoptions WHERE task_id=? AND phase='adopted'`, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !id.Valid {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	r, _, err := poolReceiptByID(ctx, q, id.String)
	if err != nil {
		return nil, err
	}
	if r.Result == nil || r.Result.Lock == nil || r.Ref.TaskRef != taskID {
		return nil, model.ErrConflict
	}
	out.Lock = r.Result.Lock
	return out, nil
}

func RequirePoolLock(ctx context.Context, store storage.Store, ref coord.PoolOperationRef, key coord.ReceiptRef) (*CompletionLock, error) {
	q, err := completionSQL(store)
	if err != nil {
		return nil, err
	}
	r, _, err := poolReceiptByID(ctx, q, key.OperationID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if r.Ref.Receipt() != key || r.Disposition != coord.Applied || r.Ref.Kind != coord.KindLock ||
		r.Ref.Grant == nil || r.Ref.RowKey != ref.RowKey || r.Ref.Run.RunID != ref.Run.RunID ||
		r.Ref.TaskRef != ref.TaskRef || r.Ref.Scope != ref.Scope || *r.Ref.Grant != *ref.Grant {
		return nil, &PoolRefusalError{coord.OwnershipConflict}
	}
	task, err := store.GetTask(ctx, ref.TaskRef)
	if err != nil {
		return nil, err
	}
	current, err := readCompletionLock(ctx, q, task.ID)
	if err != nil {
		return nil, err
	}
	var marked bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatch_pool_adoptions
		WHERE row_key=? AND phase='adopted' AND lock_operation_id=?)`, ref.RowKey, key.OperationID).Scan(&marked)
	if err == nil && (!marked || current == nil || *current != poolLockTuple(r.Ref) || task.LockedBy != current.LockerID) {
		err = &PoolRefusalError{coord.OwnershipConflict}
	}
	return current, err
}

type poolLockUndo struct {
	Previous              *coord.PoolLockRef
	ClaimedBy, AssignedTo string
	ClaimedAt             *string
}

func AdmitPoolLock(ctx context.Context, store storage.Store, c coord.PoolCommand, claim func(string) error) ([]byte, error) {
	q, err := completionSQL(store)
	if err != nil {
		return nil, err
	}
	ref := c.Ref
	task, err := store.GetTask(ctx, ref.TaskRef)
	if err != nil {
		return nil, err
	}
	var available bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatch_pool_adoptions
		WHERE row_key=? AND task_id=? AND run_id=? AND phase='adopted')
		AND NOT EXISTS(SELECT 1 FROM adhoc_task_guards WHERE task_id=?)`,
		ref.RowKey, ref.TaskRef, ref.Run.RunID, ref.TaskRef).Scan(&available)
	if err != nil {
		return nil, err
	}
	if !available {
		return nil, &PoolRefusalError{coord.OwnershipConflict}
	}
	held, err := processTaskHeld(ctx, q, ref.TaskRef)
	if err != nil {
		return nil, err
	}
	if held {
		return nil, &PoolRefusalError{coord.PredecessorUnproven}
	}
	view, err := ReadPoolTask(ctx, store, ref.TaskRef)
	if err != nil {
		return nil, err
	}
	prior := c.Lock.Predecessor
	if (prior == nil) != (view.Lock == nil) || prior != nil && *prior != *view.Lock {
		return nil, &PoolRefusalError{coord.PredecessorUnproven}
	}
	undo := poolLockUndo{Previous: prior, ClaimedBy: task.ClaimedBy, AssignedTo: task.AssignedTo}
	if task.ClaimedAt != nil {
		at := timefmt.Format(*task.ClaimedAt)
		undo.ClaimedAt = &at
	}
	if prior == nil {
		current, err := readCompletionLock(ctx, q, task.ID)
		if err != nil {
			return nil, err
		}
		if current != nil || task.LockedBy != "" {
			return nil, &PoolRefusalError{coord.OwnershipConflict}
		}
	} else {
		old := ref
		old.Grant = &prior.Grant
		before, err := RequirePoolLock(ctx, store, old, prior.Receipt)
		if err != nil {
			return nil, err
		}
		if err := deleteExactCompletionLock(ctx, q, *before); err != nil {
			return nil, err
		}
	}
	if err := claim(task.LockedBy); err != nil {
		return nil, err
	}
	task, err = store.GetTask(ctx, ref.TaskRef)
	if err != nil {
		return nil, err
	}
	want := poolLockTuple(ref)
	if _, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{LockedBy: &want.LockerID, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
		return nil, err
	}
	if err := RecordCompletionLock(ctx, store, want); err != nil {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, `UPDATE dispatch_pool_adoptions SET lock_operation_id=? WHERE row_key=?`,
		ref.OperationID, ref.RowKey); err != nil {
		return nil, err
	}
	return json.Marshal(undo)
}

type poolTerminalKey struct{}

// AuthorizePoolTerminal binds the queue-free pause path to the exact lock in
// the caller's existing writer transaction.
func AuthorizePoolTerminal(ctx context.Context, store storage.Store, ref coord.PoolOperationRef, lock coord.ReceiptRef) (context.Context, error) {
	if _, err := RequirePoolLock(ctx, store, ref, lock); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, poolTerminalKey{}, ref.TaskRef), nil
}

func ReleasePoolLock(ctx context.Context, store storage.Store, c coord.PoolCommand,
	restore func(locker, claimant, assignee string, claimedAt *time.Time, compensate bool) error) error {
	ref, release := c.Ref, c.Release
	lock, err := RequirePoolLock(ctx, store, ref, release.Lock)
	if err != nil {
		return err
	}
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	basis, undoRaw, err := poolReceiptByID(ctx, q, release.Basis.OperationID)
	if err != nil {
		return err
	}
	if basis.Ref.Receipt() != release.Basis || basis.Ref.Grant == nil || *basis.Ref.Grant != *ref.Grant ||
		basis.Ref.RowKey != ref.RowKey || basis.Ref.Scope != ref.Scope || basis.Disposition != coord.Applied {
		return &PoolRefusalError{coord.OwnershipConflict}
	}
	var undo poolLockUndo
	var claimedAt *time.Time
	var locker string
	var previous any
	phase := "closed"
	compensate := release.Mode == coord.ReleasePreEntry
	if compensate {
		if release.Basis != release.Lock || basis.Ref.Kind != coord.KindLock {
			return &PoolRefusalError{coord.OwnershipConflict}
		}
		var entered bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatch_pool_receipts
			WHERE row_key=? AND generation=? AND slot='ack' AND disposition='applied')`, ref.RowKey, ref.Grant.Generation).Scan(&entered); err != nil {
			return err
		}
		if entered {
			return &PoolRefusalError{coord.OwnershipConflict}
		}
		if err := json.Unmarshal(undoRaw, &undo); err != nil {
			return err
		}
		if undo.ClaimedAt != nil {
			at, err := timefmt.Parse(*undo.ClaimedAt)
			if err != nil {
				return err
			}
			claimedAt = &at
		}
		if undo.Previous != nil {
			locker, previous = undo.Previous.Grant.WorkerID, undo.Previous.Receipt.OperationID
		}
		phase = "adopted"
	} else if basis.Ref.Slot != "terminal" {
		return &PoolRefusalError{coord.OwnershipConflict}
	}
	var parked *model.Task
	if basis.Ref.Kind == coord.KindEscalate {
		parked, err = store.GetTask(ctx, ref.TaskRef)
		if err != nil {
			return err
		}
	}
	if err := deleteExactCompletionLock(ctx, q, *lock); err != nil {
		return err
	}
	if err := restore(locker, undo.ClaimedBy, undo.AssignedTo, claimedAt, compensate); err != nil {
		return err
	}
	if parked != nil {
		unlocked, err := store.GetTask(ctx, ref.TaskRef)
		if err != nil {
			return err
		}
		if err = advanceParkedGeneration(ctx, q, parked, unlocked); err != nil {
			return err
		}
	}
	if undo.Previous != nil {
		prior := ref
		prior.Grant = &undo.Previous.Grant
		if err := RecordCompletionLock(ctx, store, poolLockTuple(prior)); err != nil {
			return err
		}
	}
	result, err := q.ExecContext(ctx, `UPDATE dispatch_pool_adoptions SET phase=?,lock_operation_id=?
		WHERE row_key=? AND phase='adopted' AND lock_operation_id=?`,
		phase, previous, ref.RowKey, release.Lock.OperationID)
	if err != nil {
		return err
	}
	return requireRowsAffected(result, "release pool lock", &PoolRefusalError{coord.OwnershipConflict})
}
