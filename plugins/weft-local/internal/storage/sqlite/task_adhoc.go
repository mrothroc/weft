// Provider-owned task guards and retained receipts complement signed references.
// Historical receipt reads never admit an effect; all new writes use v2 slots.

package sqlite

import (
	"context"
	"fmt"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Only the coordination transaction supplies this capability after core fencing.
type adhocMutationKey struct{}

func AdhocMutationContext(ctx context.Context, binding string) context.Context {
	return context.WithValue(ctx, adhocMutationKey{}, binding)
}
func adhocTaskMutationSQL(ctx context.Context) (string, string) {
	binding, _ := ctx.Value(adhocMutationKey{}).(string)
	return `(NOT EXISTS(SELECT 1 FROM adhoc_task_guards ag WHERE ag.task_id=tasks.id) OR EXISTS(SELECT 1 FROM adhoc_task_guards ag WHERE ag.task_id=tasks.id AND ag.binding_id=?))`, binding
}
func AdhocTaskWriter(ctx context.Context, store storage.Store) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE tasks SET id=id WHERE 0`)
	return err
}
func AdhocStoreID(ctx context.Context, store storage.Store) (string, error) {
	var id string
	read := func(tx storage.Store) error {
		q, err := completionSQL(tx)
		if err != nil {
			return err
		}
		return q.QueryRowContext(ctx, `SELECT value FROM _weft_meta WHERE key='adhoc_store_id'`).Scan(&id)
	}
	var err error
	if _, inside := store.(*txStore); inside {
		err = read(store)
	} else {
		err = ownTxOn(ctx, store, read)
	}
	if err == nil && id == "" {
		err = model.ErrConflict
	}
	return id, err
}
func ReadAdhocTaskReceipt(ctx context.Context, store storage.Store, p daemonproto.TaskAdhocParams) (daemonproto.TaskAdhocReceipt, error) {
	q, err := completionSQL(store)
	if err != nil {
		return daemonproto.TaskAdhocReceipt{}, err
	}
	i := p.Intent
	a := i.Authority
	var raw []byte
	err = q.QueryRowContext(ctx, `SELECT receipt FROM adhoc_task_receipts WHERE operation_id=? AND binding_id=? AND task_id=? AND run_id=? AND attempt=? AND lease_generation=? AND kind=? AND request_digest=?`, p.Operation.ID, i.BindingID, a.TaskRef, a.Run.RunID, a.Run.Attempt, a.Run.Lease.Generation, p.Operation.Kind, p.Operation.Digest).Scan(&raw)
	if err != nil {
		return daemonproto.TaskAdhocReceipt{}, err
	}
	return daemonproto.DecodeArchivedTaskAdhocReceipt(raw, p)
}

// Savepoints make a refused command's receipt durable without its partial effects.
func AdhocSavepoint(ctx context.Context, store storage.Store, begin bool) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	if begin {
		_, err = q.ExecContext(ctx, `SAVEPOINT adhoc_effect`)
	} else {
		_, err = q.ExecContext(ctx, `ROLLBACK TO adhoc_effect`)
		if err == nil {
			t, err := completionTransactionStore(store)
			if err != nil {
				return err
			}
			// This savepoint owns the coordination transaction's sole effect. Discard
			// buffered exports from its rolled-back task writes as well as SQL state.
			t.postCommit = nil
		}
	}
	return err
}

func checkAdhocReservationAvailable(ctx context.Context, store storage.Store, taskID string) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	// A lease which expired or has uncertain old engine history is not dead proof.
	var holds int
	err = q.QueryRowContext(ctx, "SELECT "+adhocReservationPoolHoldsSQL()+`+(SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=? AND `+dispatchTaskHeldSQL("")+`)`, taskID, taskID, taskID).Scan(&holds)
	if err != nil {
		return err
	}
	if holds != 0 {
		return fmt.Errorf("pool execution or completion hold requires drain recovery: %w", model.ErrConflict)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.LockedBy != "" {
		return fmt.Errorf("task completion lock is held: %w", model.ErrConflict)
	}

	return nil
}

func releaseAdhocTask(ctx context.Context, store storage.Store, taskID, binding, actor string) error {
	// Scope mutations only after the exact stored binding has been validated.
	ctx = AdhocMutationContext(ctx, binding)
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.LockedBy != actor {
		return model.ErrConflict
	}
	empty := ""
	unlocked, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{LockedBy: &empty, ExpectedUpdatedAt: &task.UpdatedAt})
	if err != nil {
		return err
	}
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	if err = advanceParkedGeneration(ctx, q, task, unlocked); err != nil {
		return err
	}
	// Close only this actor's work sessions; no task verdict or claimant mutation.
	sessions, err := store.ListWorkSessions(ctx, storage.WorkSessionFilter{TaskID: task.ID, AgentID: actor, Status: model.WorkSessionStatusActive})
	if err != nil {
		return err
	}
	for _, session := range sessions {
		if session.Metadata["adhoc_binding_id"] != binding {
			continue
		}
		if _, err := store.EndWorkSession(ctx, session.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded, Metadata: map[string]string{"terminal_reason": "adhoc_binding_retired"}}); err != nil {
			return err
		}
	}
	_, err = q.ExecContext(ctx, `DELETE FROM adhoc_task_guards WHERE binding_id=? AND task_id=?`, binding, task.ID)
	return err
}
