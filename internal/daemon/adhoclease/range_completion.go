package adhoclease

import (
	"context"
	"database/sql"
	"wefthq.dev/weft/core/timefmt"
)

// SubmitRangeTerminal commits the scoped seal and the host's sole terminal
// receipt together under the live grant fence. The hook must use this connection
// and must not issue provider RPCs or open another writer transaction.
func (s *Store) SubmitRangeTerminal(ctx context.Context, g Grant, op Operation, seal func(*sql.Conn) error) error {
	if op.Kind != "complete" || seal == nil {
		return ErrConflict
	}
	return s.submitTerminal(ctx, g, op, func(conn *sql.Conn) error {
		if err := s.checkRangeSeal(ctx, conn, g); err != nil {
			return err
		}
		return seal(conn)
	})
}

// SettleRange acknowledges eligibility only after the exact terminal and release
// receipts exist, the attachment is closed, and execution authority is fenced.
// It authorizes bookkeeping only and never restores execution permission.
func (s *Store) SettleRange(ctx context.Context, g Grant, b TaskBinding, terminalReceipt Receipt, release Operation, settle func(*sql.Conn) error) error {
	if settle == nil || terminalReceipt.Kind != "complete" || release.Kind != "release" {
		return ErrConflict
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, Recovery); err != nil {
			return err
		}
		return s.write(ctx, func(conn *sql.Conn) error {
			var count int
			err := conn.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_grants g JOIN adhoc_task_bindings b ON b.lease_token=g.lease_token JOIN adhoc_operations t ON t.operation_id=g.terminal_operation_id JOIN adhoc_operations r ON r.lease_token=g.lease_token WHERE g.lease_token=? AND g.state='revoked' AND b.binding_id=? AND b.phase='closed' AND b.plugin_owner=? AND b.plugin_store_id=? AND b.actor_id=? AND b.reservation_id=? AND t.operation_id=? AND t.request_digest=? AND t.kind='complete' AND t.state='confirmed' AND r.operation_id=? AND r.request_digest=? AND r.kind='release' AND r.state='confirmed'`, g.Run.Lease.Token, b.ID, b.PluginOwner, b.StoreID, b.ActorID, b.ReservationID, terminalReceipt.OperationID, terminalReceipt.Digest, release.ID, release.Digest).Scan(&count)
			if err != nil {
				return err
			}
			if count != 1 {
				return ErrConflict
			}
			return settle(conn)
		})
	})
}

func (s *Store) checkRangeSeal(ctx context.Context, conn *sql.Conn, g Grant) error {
	predicate, args, err := s.identity(g)
	if err != nil {
		return err
	}
	var expires string
	err = conn.QueryRowContext(ctx, `SELECT expires_at FROM adhoc_grants WHERE `+predicate+` AND state='settling' AND generation=(SELECT generation_counter FROM adhoc_run_epochs WHERE run_id=adhoc_grants.run_id)`, args...).Scan(&expires)
	if err != nil {
		return err
	}
	expiry, err := timefmt.Parse(expires)
	if err != nil {
		return err
	}
	if !s.now().Before(expiry) {
		return ErrConflict
	}
	return nil
}

// CheckRangeBinding checks the captured policy attachment on the terminal
// transaction's connection, after acquiring its writer and grant fence.
func (s *Store) CheckRangeBinding(ctx context.Context, conn *sql.Conn, g Grant, b TaskBinding) error {
	var count int
	err := conn.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_task_bindings WHERE binding_id=? AND lease_token=? AND plugin_owner=? AND plugin_store_id=? AND task_ref=? AND actor_id=? AND reservation_id=? AND phase IN ('active','close_pending')`, b.ID, g.Run.Lease.Token, b.PluginOwner, b.StoreID, g.TaskRef, b.ActorID, b.ReservationID).Scan(&count)
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}
