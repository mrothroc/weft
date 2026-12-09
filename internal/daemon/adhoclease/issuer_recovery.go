package adhoclease

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// RecoverTaskEffect reads private grant/binding identity only from this host's
// retained journal. The public reference cannot supply a bearer capability.
func (s *Store) RecoverTaskEffect(ctx context.Context, p daemonproto.AdhocEffectParams) (g Grant, b TaskBinding, err error) {
	err = s.withGate(ctx, p.Operation.Run.RunID, false, func() error {
		raw, e := json.Marshal(p)
		if e != nil {
			return e
		}
		var token string
		if e = s.db.QueryRowContext(ctx, `SELECT lease_token FROM adhoc_issued_references WHERE reference_id=? AND operation_id=? AND request=?`, p.Reference.Claims.ReferenceID, p.Operation.OperationID, raw).Scan(&token); e != nil {
			return e
		}
		g, e = historicalGrant(ctx, s.db, token)
		if e != nil {
			return e
		}
		if e = s.CheckReference(ctx, g); e != nil {
			return e
		}
		return s.db.QueryRowContext(ctx, `SELECT binding_id,reservation_id,plugin_owner,plugin_store_id,actor_id FROM adhoc_task_bindings WHERE binding_id=? AND lease_token=?`, p.Operation.BindingID, token).Scan(&b.ID, &b.ReservationID, &b.PluginOwner, &b.StoreID, &b.ActorID)
	})
	return g, b, err
}

func (s *Store) UnresolvedTaskEffects(ctx context.Context, g Grant) (pending []daemonproto.AdhocEffectParams, err error) {
	err = s.withGate(ctx, g.Run.RunID, false, func() (err error) {
		if e := s.CheckReference(ctx, g); e != nil {
			return e
		}
		rows, e := s.db.QueryContext(ctx, `SELECT request FROM adhoc_issued_references WHERE lease_token=? AND outcome IS NULL`, g.Run.Lease.Token)
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, rows.Close()) }()
		for rows.Next() {
			var raw []byte
			if e = rows.Scan(&raw); e != nil {
				return e
			}
			p, e := daemonproto.DecodeAdhocEffectParams(raw)
			if e != nil {
				return e
			}
			pending = append(pending, p)
		}
		return rows.Err()
	})
	return pending, err
}
