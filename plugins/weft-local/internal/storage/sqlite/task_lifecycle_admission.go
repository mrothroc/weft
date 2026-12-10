package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func taskAcquisitionRequired(task string) error {
	e := daemonproto.ErrorWithKind("CONFLICT", "current task acquisition is required", daemonproto.ErrorKindLifecycleFenced)
	e.Details["reason"] = "acquisition_required"
	e.Details["task_id"] = task
	return e
}
func (s *SQLiteStore) WithTaskLifecycleAdmission(ctx context.Context, task, operation string, fn func(storage.Store) error) error {
	// Preserve ordinary-task service collaborators and historical transaction
	// semantics. Concurrent first scheduler grants are still excluded by the
	// shared predicate in every final lifecycle CAS and progress INSERT.
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?`, task).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		return fn(nil)
	}
	return s.ownTx(ctx, func(store storage.Store) error {
		return store.(*txStore).WithTaskLifecycleAdmission(ctx, task, operation, fn)
	})
}
func (t *txStore) WithTaskLifecycleAdmission(ctx context.Context, task, operation string, fn func(storage.Store) error) error {
	if p := t.dispatchMutation; p != nil {
		if p.authority != nil && p.authority.operation == task || p.authority == nil && p.binding.TaskID == task {
			return fn(t)
		}
		return taskAcquisitionRequired(task)
	}
	if err := dispatchReservationWriter(ctx, t.tx, ""); err != nil {
		return err
	}
	h, err := t.executionHead(ctx, task)
	if errors.Is(err, sql.ErrNoRows) {
		return fn(t)
	}
	if err != nil {
		return err
	}
	switch h.holder {
	case "scheduler":
		return taskAcquisitionRequired(task)
	case "interactive":
		if h.phase != "active" {
			return taskAcquisitionRequired(task)
		}
		if err = t.validateExecutionClaim(ctx, h); err != nil {
			return err
		}
	case "none":
		if h.phase != "released" && h.phase != "settled" {
			return taskAcquisitionRequired(task)
		}
	default:
		return taskAcquisitionRequired(task)
	}
	independent := false
	if lease, ok := ctx.Value(leaseTransactionKey{}).(leaseTransaction); ok && lease.tx == t.tx {
		independent = true
	}
	if _, binding := adhocTaskMutationSQL(ctx); binding != "" {
		independent = true
	}
	if operation == "claim" && !independent {
		holds, e := competingDispatchTaskHolds(ctx, t.tx, task, h.dispatchAuthority)
		if e != nil {
			return e
		}
		if holds != 0 {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
	}
	if err = fn(t); err != nil {
		return err
	}
	if operation == "claim" {
		// Independently admitted worker/ad hoc callbacks keep their existing
		// authority owner. This only avoids relabeling them as interactive; it
		// never exempts a currently scheduler-owned task above.
		if independent {
			return nil
		}
		current, e := t.GetTask(ctx, task)
		if e != nil {
			return e
		}
		_, e = t.publishExecutionHead(ctx, task, t.workflowRoot, current.ClaimedBy, "interactive", nil)
		return e
	}
	return err
}

// Called by the single final task CAS while its lifecycle transaction is held.
// Data-only updates preserve the claim and never retire an interactive epoch.
func retireInteractiveClaim(ctx context.Context, q querier, current, task *model.Task) error {
	claimChanged := current.ClaimedBy != task.ClaimedBy || current.ClaimedAt != nil && (task.ClaimedAt == nil || !current.ClaimedAt.Equal(*task.ClaimedAt))
	if current.ClaimedAt != nil && claimChanged {
		phase := "released"
		if task.CompletedAt != nil {
			phase = "settled"
		}
		if _, err := q.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET holder_kind='none',phase=?,updated_at=? WHERE authority_kind='task_execution' AND task_id=? AND holder_kind='interactive' AND claimant=? AND claimed_at=?`, phase, formatTime(task.UpdatedAt), current.ID, current.ClaimedBy, formatTime(*current.ClaimedAt)); err != nil {
			return err
		}
	}
	return nil
}
