package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (s *Store) CancelTaskEffect(ctx context.Context, g Grant, p daemonproto.AdhocEffectParams) (control daemonproto.AdhocCancelParams, err error) {
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		if e := s.CheckReference(ctx, g); e != nil {
			return e
		}
		raw, e := json.Marshal(p)
		if e != nil {
			return e
		}
		var epoch string
		if e = s.db.QueryRowContext(ctx, `SELECT epoch FROM adhoc_issued_references WHERE reference_id=? AND lease_token=? AND request=?`, p.Reference.Claims.ReferenceID, g.Run.Lease.Token, raw).Scan(&epoch); e != nil {
			return e
		}
		key, e := s.issuerKey(epoch)
		if e != nil {
			return e
		}
		// A stable cancellation identity permits a fresh bounded authorization
		// after an unreachable provider outlives an earlier control's expiry.
		id, e := boundedContinuityDigest(struct{ Domain, Reference string }{"weft/adhoc-cancellation-id/v1", p.Reference.Claims.ReferenceID})
		if e != nil {
			return e
		}
		now := s.now().UTC()
		claims, e := daemonproto.NewAdhocCancelClaims(p.Reference, id, now, now.Add(time.Minute))
		if e != nil {
			return e
		}
		claims.NotBefore = now.Add(-2 * referenceClockSkew)
		control, e = daemonproto.SignAdhocCancellation(claims, p.Reference, key)
		return e
	})
	if err != nil {
		return daemonproto.AdhocCancelParams{}, err
	}
	return control, nil
}

func (s *Store) ResolveTaskCancellation(ctx context.Context, g Grant, p daemonproto.AdhocEffectParams, control daemonproto.AdhocCancelParams, raw json.RawMessage) error {
	result, err := daemonproto.DecodeAdhocCancelResult(raw, control)
	if err != nil {
		return err
	}
	if control.Reference != p.Reference {
		// Claims contain a stage pointer: compare the exact serialized identities.
		a, _ := json.Marshal(control.Reference)
		b, _ := json.Marshal(p.Reference)
		if string(a) != string(b) {
			return ErrConflict
		}
	}
	if result.Receipt.Outcome == "already_committed" {
		var receipt daemonproto.AdhocEffectReceipt
		if err = daemonproto.DecodeClosed(result.Receipt.Receipt, &receipt); err != nil {
			return err
		}
		response, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: true, Receipt: receipt})
		if err != nil {
			return err
		}
		return s.ResolveTaskEffect(ctx, g, p, response)
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(c *sql.Conn) error {
			if err := s.CheckReference(ctx, g); err != nil {
				return err
			}
			expected, err := json.Marshal(p)
			if err != nil {
				return err
			}
			tombstone := result.Receipt.Receipt
			r, err := c.ExecContext(ctx, `UPDATE adhoc_issued_references SET outcome=?,outcome_kind='cancelled' WHERE reference_id=? AND lease_token=? AND request=? AND (outcome IS NULL OR (outcome_kind='cancelled' AND outcome=?))`, []byte(tombstone), p.Reference.Claims.ReferenceID, g.Run.Lease.Token, expected, []byte(tombstone))
			if err != nil {
				return err
			}
			n, err := r.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConflict
			}
			if _, err = c.ExecContext(ctx, `UPDATE adhoc_operations SET state='refused' WHERE operation_id=? AND lease_token=? AND state IN ('uncertain','refused')`, p.Operation.OperationID, g.Run.Lease.Token); err != nil {
				return err
			}
			if p.Operation.Kind == "reserve" {
				if _, err = c.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET guard_absent=1 WHERE binding_id=?`, p.Operation.BindingID); err != nil {
					return err
				}
				_, err = c.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=?`, p.Operation.BindingID)
			}
			// Cancelling release proves no release happened, never guard absence.
			return err
		})
	})
}
