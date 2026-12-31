package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/timefmt"
)

// TaskBinding is opaque policy attachment identity, not a lease authority.
type TaskBinding struct{ ID, ReservationID, PluginOwner, StoreID, ActorID string }

func (s *Store) RequestTaskBinding(ctx context.Context, g Grant, owner, storeID, actor string) (TaskBinding, error) {
	b := TaskBinding{uuid.NewString(), uuid.NewString(), owner, storeID, actor}
	if g.TaskRef == "" || owner == "" || storeID == "" || actor == "" {
		return TaskBinding{}, ErrConflict
	}
	identity := captureDispatcherIdentity(ctx, b.ID)
	err := s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, Acquiring); err != nil {
			return err
		}
		return s.write(ctx, func(q *sql.Conn) error {
			var draining int
			if err := q.QueryRowContext(ctx, `SELECT draining FROM adhoc_issuer_epochs WHERE current=1`).Scan(&draining); err != nil {
				return err
			}
			if draining != 0 {
				return referenceRecoveryRequired()
			}
			// Refuse before the INSERT when the task already has an unresolved
			// binding. BEGIN IMMEDIATE serializes writers, so this SELECT sees any
			// committed binding and avoids leaning on the unique index alone.
			var unresolved string
			if e := q.QueryRowContext(ctx, `SELECT binding_id FROM adhoc_task_bindings WHERE plugin_owner=? AND plugin_store_id=? AND task_ref=? AND phase<>'closed' LIMIT 1`, b.PluginOwner, b.StoreID, g.TaskRef).Scan(&unresolved); e == nil {
				return errTaskBindingRetained
			} else if !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO adhoc_task_bindings(binding_id,lease_token,plugin_owner,plugin_store_id,task_ref,actor_id,phase,reservation_id) VALUES(?,?,?,?,?,?,'requested',?)`, b.ID, g.Run.Lease.Token, b.PluginOwner, b.StoreID, g.TaskRef, b.ActorID, b.ReservationID); err != nil {
				// The unique-index backstop for two dispatches that raced past the
				// pre-check: the losing side reports the retained binding.
				if isUnresolvedTaskBindingConflict(err) {
					return errTaskBindingRetained
				}
				return err
			}
			return s.insertDispatcherIdentity(ctx, q, g, identity)
		})
	})
	if err != nil {
		if errors.Is(err, errTaskBindingRetained) {
			if row, lookupErr := s.RetainedTaskBinding(ctx, g.SourceRoot, b.PluginOwner, b.StoreID, g.TaskRef); lookupErr == nil && row != nil {
				return TaskBinding{}, TaskBindingRetainedFailure(*row)
			}
			return TaskBinding{}, &TaskBindingRetainedError{TaskRef: g.TaskRef}
		}
		return TaskBinding{}, err
	}
	return b, nil
}
func (s *Store) requireTaskBinding(ctx context.Context, g Grant, b TaskBinding) error {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_task_bindings WHERE binding_id=? AND lease_token=? AND plugin_owner=? AND plugin_store_id=? AND task_ref=? AND actor_id=? AND reservation_id=? AND phase<>'closed'`, b.ID, g.Run.Lease.Token, b.PluginOwner, b.StoreID, g.TaskRef, b.ActorID, b.ReservationID).Scan(&count)
	if err == nil && count != 1 {
		err = ErrConflict
	}
	return err
}
func (s *Store) RememberTaskReservation(ctx context.Context, g Grant, b TaskBinding, op Operation, receipt json.RawMessage) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.requireTaskBinding(ctx, g, b); err != nil {
			return err
		}
		if err := verifyOperation(ctx, s.db, g, op); err != nil {
			return err
		}
		var confirmed int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE operation_id=? AND state='confirmed'`, op.ID).Scan(&confirmed); err != nil {
			return err
		}
		if confirmed != 1 || op.Kind != "reserve" || !json.Valid(receipt) {
			return ErrConflict
		}
		result, err := s.exec(ctx, `UPDATE adhoc_task_bindings SET phase='reserved',reservation_digest=?,plugin_receipt=? WHERE binding_id=? AND phase='requested'`, op.Digest, []byte(receipt), b.ID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			// Exact receipt recovery replays an acknowledged reservation after the
			// binding moved on; that replay is a no-op. A recorded reservation must
			// match. None is recorded only when the binding was held or closing before
			// its receipt arrived; activation always records one first.
			var phase string
			var recorded sql.NullString
			if err := s.db.QueryRowContext(ctx, `SELECT phase,reservation_digest FROM adhoc_task_bindings WHERE binding_id=?`, b.ID).Scan(&phase, &recorded); err != nil {
				return err
			}
			if recorded.Valid {
				if recorded.String != op.Digest {
					return ErrConflict
				}
				return nil
			}
			if phase != "held" && phase != "close_pending" {
				return ErrConflict
			}
			return nil
		}
		if n != 1 {
			return ErrConflict
		}
		return nil
	})
}
func (s *Store) ActivateTaskBinding(ctx context.Context, g Grant, b TaskBinding) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, Acquiring); err != nil {
			return err
		}
		if err := s.requireTaskBinding(ctx, g, b); err != nil {
			return err
		}
		return s.write(ctx, func(q *sql.Conn) error {
			var count int
			if err := q.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_task_bindings WHERE binding_id=? AND phase='reserved' AND plugin_receipt IS NOT NULL`, b.ID).Scan(&count); err != nil {
				return err
			}
			if count != 1 {
				return ErrConflict
			}
			if _, err := q.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='active' WHERE binding_id=?`, b.ID); err != nil {
				return err
			}
			result, err := q.ExecContext(ctx, `UPDATE adhoc_grants SET state='active' WHERE lease_token=? AND state='acquiring'`, g.Run.Lease.Token)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConflict
			}
			return nil
		})
	})
}

// CloseTaskIntent is invocation/recovery bookkeeping only. It releases nothing.
// A binding already closed by an acknowledged refusal needs no close intent.
func (s *Store) CloseTaskIntent(ctx context.Context, g Grant, b TaskBinding) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.CheckReference(ctx, g); err != nil {
			return err
		}
		var phase string
		err := s.db.QueryRowContext(ctx, `SELECT phase FROM adhoc_task_bindings WHERE binding_id=? AND lease_token=? AND plugin_owner=? AND plugin_store_id=? AND task_ref=? AND actor_id=? AND reservation_id=?`,
			b.ID, g.Run.Lease.Token, b.PluginOwner, b.StoreID, g.TaskRef, b.ActorID, b.ReservationID).Scan(&phase)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if phase == "closed" {
			return nil
		}
		return s.deferBindingIntent(ctx, b, nil)
	})
}
func (s *Store) FinishTaskBinding(ctx context.Context, g Grant, b TaskBinding, op Operation, receipt json.RawMessage) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, Recovery); err != nil {
			return err
		}
		if op.Kind != "release" || !json.Valid(receipt) {
			return ErrConflict
		}
		if err := verifyOperation(ctx, s.db, g, op); err != nil {
			return err
		}
		if err := s.recoveryReady(ctx, g, op); err != nil {
			return err
		}
		var confirmed int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE operation_id=? AND state='confirmed'`, op.ID).Scan(&confirmed); err != nil {
			return err
		}
		if confirmed != 1 {
			return ErrConflict
		}
		result, err := s.exec(ctx, `UPDATE adhoc_task_bindings SET phase='closed',plugin_receipt=? WHERE binding_id=? AND lease_token=? AND plugin_owner=? AND plugin_store_id=? AND actor_id=? AND reservation_id=?`, []byte(receipt), b.ID, g.Run.Lease.Token, b.PluginOwner, b.StoreID, b.ActorID, b.ReservationID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrConflict
		}
		return nil
	})
}

// PrepareRemoteTerminal reserves the physical operation selected by the existing
// finalizer. It does not acknowledge a provider effect before its receipt exists.
func (s *Store) PrepareRemoteTerminal(ctx context.Context, g Grant, op Operation) error {
	if !terminal(op.Kind) {
		return ErrConflict
	}
	if err := op.validate(); err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.unresolvedReferences(ctx, s.db, g.Run.Lease.Token); err != nil {
			return err
		}
		if err := s.check(ctx, g, Active); err != nil {
			return err
		}
		return s.write(ctx, func(q *sql.Conn) error {
			result, err := q.ExecContext(ctx, `UPDATE adhoc_grants SET state='settling',terminal_operation_id=? WHERE lease_token=? AND state='active' AND terminal_operation_id IS NULL`, op.ID, g.Run.Lease.Token)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConflict
			}
			_, err = q.ExecContext(ctx, `INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at) VALUES(?,?,?,?,?,?,?,?,'pending',?)`, op.ID, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt, g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload), timefmt.Format(s.now().UTC()))
			return err
		})
	})
}

func (s *Store) CheckActiveTaskBinding(ctx context.Context, g Grant, b TaskBinding) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, Active); err != nil {
			return err
		}
		if err := s.requireTaskBinding(ctx, g, b); err != nil {
			return err
		}
		var phase string
		if err := s.db.QueryRowContext(ctx, `SELECT phase FROM adhoc_task_bindings WHERE binding_id=?`, b.ID).Scan(&phase); err != nil {
			return err
		}
		if phase != "active" {
			return ErrConflict
		}
		return nil
	})
}

// AbandonUnadmitted runs only after hard fencing. Pending proves the receiver
// never crossed WithGrantEffect; late RPC delivery is now fenced. Uncertain is
// deliberately refused and requires the provider's exact committed receipt.
func (s *Store) AbandonUnadmitted(ctx context.Context, g Grant, b TaskBinding, op Operation) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, Recovery); err != nil {
			return err
		}
		if err := s.requireTaskBinding(ctx, g, b); err != nil {
			return err
		}
		if err := verifyOperation(ctx, s.db, g, op); err != nil {
			return err
		}
		return s.write(ctx, func(q *sql.Conn) error {
			result, err := q.ExecContext(ctx, `UPDATE adhoc_operations SET state='refused' WHERE operation_id=? AND state='pending'`, op.ID)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConflict
			}
			if op.Kind == "reserve" {
				if _, err := q.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=? AND phase='requested'`, b.ID); err != nil {
					return err
				}
				// A pending, never-issued v2 reserve has no provider capability to
				// consume. This proof does not apply to an issued/cancelled release.
				if _, err := q.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET guard_absent=1 WHERE binding_id=? AND NOT EXISTS(SELECT 1 FROM adhoc_issued_references WHERE binding_id=?)`, b.ID, b.ID); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func (s *Store) HoldTaskBinding(ctx context.Context, g Grant, b TaskBinding, reason string) error {
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.CheckReference(ctx, g); err != nil {
			return err
		}
		if err := s.requireTaskBinding(ctx, g, b); err != nil {
			return err
		}
		return s.deferBindingIntent(ctx, b, &reason)
	})
}

// RejectTaskReservation closes a never-activated attachment after its exact
// committed refusal has been acknowledged. It grants no task effect permission.
func (s *Store) RejectTaskReservation(ctx context.Context, g Grant, b TaskBinding, op Operation, raw json.RawMessage) error {
	if op.Kind != "reserve" || !json.Valid(raw) {
		return ErrConflict
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.CheckReference(ctx, g); err != nil {
			return err
		}
		if err := verifyOperation(ctx, s.db, g, op); err != nil {
			return err
		}
		var state string
		if err := s.db.QueryRowContext(ctx, `SELECT state FROM adhoc_grants WHERE lease_token=?`, g.Run.Lease.Token).Scan(&state); err != nil {
			return err
		}
		if state != "acquiring" && state != "revoked" {
			return ErrConflict
		}
		var confirmed int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE operation_id=? AND state='confirmed'`, op.ID).Scan(&confirmed); err != nil {
			return err
		}
		if confirmed != 1 {
			return ErrConflict
		}
		result, err := s.exec(ctx, `UPDATE adhoc_task_bindings SET phase='closed',plugin_receipt=? WHERE binding_id=? AND lease_token=? AND plugin_owner=? AND plugin_store_id=? AND actor_id=? AND reservation_id=? AND phase IN ('requested','held','closed')`, []byte(raw), b.ID, g.Run.Lease.Token, b.PluginOwner, b.StoreID, b.ActorID, b.ReservationID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrConflict
		}
		return nil
	})
}
