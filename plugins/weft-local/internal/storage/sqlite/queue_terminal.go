package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// queueTerminalForTaskSQL marks every non-terminal queue row of a task as
// failed. Task IDs are unique among queue rows in the pending/leased states
// (the enqueue path inserts one row per dispatch and the terminal report
// releases it), so the task_id predicate addresses exactly the row the paused
// task was running.
const queueTerminalForTaskSQL = `UPDATE task_queue
	 SET status = ?, terminal_at = datetime('now'), lease_expires_at = NULL
	 WHERE task_id = ? AND status IN (?, ?)`

// PauseForEscalation parks a task as escalated AND terminalizes its queue row in
// ONE transaction.
//
// This is the primary fix for the leaked-lease defect. Previously the pause and
// the queue sweep were two commits against the same file, so a process that died
// between them left the row 'leased'; once the lease expired, LeaseTask's
// reclaim branch handed the payload out again and the escalated workload
// re-ran. Committing both writes together makes the crash window atomic: either
// the task is still runnable and no escalation exists, or the task is escalated
// and its row can no longer be leased.
//
// The queue row is allowed to be absent: ad-hoc dispatches and queue-only
// payloads have no lifecycle row, and a task may be paused before any row was
// enqueued. In that case the write is the ordinary lifecycle patch (plus its
// atomic status history when the caller asked for one).
// Never replace this with UpdateTaskLifecycleWithAudit followed by a checked
// queue UPDATE — that reintroduces the two-commit window this method closes.
func (s *SQLiteStore) PauseForEscalation(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate, pending *storage.PendingEscalation) (*model.Task, error) {
	return pauseForEscalation(ctx, id, p, pending, func(fn func(storage.Store) error) error { return s.ownTx(ctx, fn) })
}
func (t *txStore) PauseForEscalation(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate, pending *storage.PendingEscalation) (*model.Task, error) {
	return pauseForEscalation(ctx, id, p, pending, func(fn func(storage.Store) error) error { return fn(t) })
}
func pauseForEscalation(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate, pending *storage.PendingEscalation, withTx func(func(storage.Store) error) error) (*model.Task, error) {
	if err := validatePendingEscalation(id, pending); err != nil {
		return nil, err
	}
	audit := p.LifecycleAudit()
	if p.Status() == nil {
		return nil, fmt.Errorf("escalation pause requires a status: %w", model.ErrInvalid)
	}
	if audit.WriteStatusHistory && (strings.TrimSpace(audit.ChangedBy) == "" || audit.ChangeReason == nil) {
		return nil, fmt.Errorf("audited lifecycle requires status, actor and reason: %w", model.ErrInvalid)
	}
	if audit.StatusHistoryRecorded != nil {
		*audit.StatusHistoryRecorded = false
	}
	var result *model.Task
	err := withTx(func(tx storage.Store) error {
		// The concrete txStore owns the transaction handle; the storage.Store
		// port deliberately carries no queue vocabulary.
		execer, ok := tx.(queueTerminalExecer)
		if !ok {
			return fmt.Errorf("escalation pause requires a transactional queue executor: %w", model.ErrInvalid)
		}
		// The queue write is deliberately the transaction's FIRST statement. WithTx
		// opens a deferred transaction, and in WAL mode a transaction that reads
		// first cannot upgrade to a writer once another process has committed
		// after its read: SQLite fails that upgrade with SQLITE_BUSY_SNAPSHOT
		// immediately, and busy_timeout does not retry it. Writing first takes the
		// write lock up front, under busy_timeout, before any snapshot exists
		// (BEGIN IMMEDIATE semantics; the driver can set its begin mode only per
		// connection, which would change every transaction in the plugin). Even
		// with no queue row, the UPDATE takes the write lock.
		adhoc, signedPause := ctx.Value(adhocEscalationPauseKey{}).(adhocEscalationPause)
		if signedPause && (adhoc.tx != tx || adhoc.task != id || pending == nil || adhoc.operation != pending.PauseID) {
			return model.ErrConflict
		}
		if !signedPause && ctx.Value(poolTerminalKey{}) != id {
			if err := execer.execQueueTerminal(ctx, id); err != nil {
				return err
			}
			if err := execer.holdTerminalEffectRecovery(ctx, id, pending); err != nil {
				return err
			}
		}
		current, err := tx.GetTask(ctx, id)
		if err != nil {
			return err
		}
		if pauseForEscalationAfterRead != nil {
			pauseForEscalationAfterRead()
		}
		result, err = tx.UpdateTaskLifecycle(ctx, id, p)
		if err != nil {
			return err
		}
		if audit.WriteStatusHistory {
			if _, err := tx.CreateStatusTransition(ctx, model.CreateStatusTransition{
				TaskID: id, FromStatus: string(current.Status), ToStatus: string(result.Status),
				ChangedBy: audit.ChangedBy, Reason: *audit.ChangeReason,
			}); err != nil {
				return err
			}
		}
		if err := execer.insertPendingEscalation(ctx, pending); err != nil || pending == nil {
			return err
		}
		return tx.(*txStore).bindHumanPause(ctx, result, pending)
	})
	if err != nil {
		return nil, err
	}
	if audit.StatusHistoryRecorded != nil {
		// The receipt reports what this commit wrote: an unaudited pause wrote no history row.
		*audit.StatusHistoryRecorded = audit.WriteStatusHistory
	}
	return result, nil
}

// pauseForEscalationAfterRead is a test seam, nil in production. It runs inside
// the pause transaction right after the task is read, so a test can commit a
// write from another connection at exactly the point where a transaction that
// had not yet taken the write lock would fail its upgrade.
var pauseForEscalationAfterRead func()

// queueTerminalExecer is the transaction-scoped surface that can terminalize a
// queue row inside an ambient transaction.
type queueTerminalExecer interface {
	execQueueTerminal(ctx context.Context, taskID string) error
	holdTerminalEffectRecovery(context.Context, string, *storage.PendingEscalation) error
	insertPendingEscalation(context.Context, *storage.PendingEscalation) error
}

func (t *txStore) holdTerminalEffectRecovery(ctx context.Context, task string, pending *storage.PendingEscalation) error {
	binding, bound := executor.LeaseBindingFromContext(ctx)
	if pending == nil || !bound {
		return nil
	}
	var event executor.EscalationEvent
	if err := json.Unmarshal(pending.EventJSON, &event); err != nil || event.Reason != "EXTERNAL_EFFECT_RECOVERY_REQUIRED" {
		return nil
	}
	generation, err := parseLeaseGeneration(binding.Lease)
	if err != nil {
		return err
	}
	// The guarded terminal sweep has already verified this original authority
	// in the same transaction. Ordinary terminal outcomes do not create holds.
	_, err = t.tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='held',
		external_effect_recovery_reason=? WHERE id=? AND task_id=? AND lease_generation=? AND status IN ('completed','failed')
		AND external_effect_recovery_state='evidence_required'`,
		executor.BoundedExternalEffectRecoveryCause(event.Metadata["external_effect_reason"]),
		binding.Lease.Token, task, generation)
	return err
}

// Compile-time check that the local store serves the escalation-pause port.
var _ storage.EscalationPauseStore = (*SQLiteStore)(nil)

// execQueueTerminal marks the task's pending/leased queue row failed using the
// ambient transaction, so it commits or rolls back with the lifecycle write.
func (t *txStore) execQueueTerminal(ctx context.Context, taskID string) error {
	query := queueTerminalForTaskSQL
	args := []any{queueStatusFailed, taskID, queueStatusPending, queueStatusLeased}
	if binding, bound := executor.LeaseBindingFromContext(ctx); bound {
		generation, err := parseLeaseGeneration(binding.Lease)
		if err != nil || binding.TaskID != taskID {
			return fmt.Errorf("terminal queue identity mismatch")
		}
		if _, scoped := ctx.Value(leaseTransactionKey{}).(leaseTransaction); !scoped {
			return fmt.Errorf("bound terminal sweep requires guarded transaction")
		}
		query += " AND id=? AND lease_generation=?"
		args = append(args, binding.Lease.Token, generation)
	}
	if _, err := t.tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("terminalize queue row for task %s: %w", taskID, err)
	}
	return nil
}
