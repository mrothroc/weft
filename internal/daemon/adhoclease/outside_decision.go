package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

// WithOutsideDecisionSelection is an opt-in core evidence effect. No runtime
// path calls it before ownership activation. The captured grant, native gate,
// writer reservation and transaction-scoped predicate form one authority boundary.
// The callback may write only neutral evidence in this same daemon database; no
// provider call or other external effect is permitted while holding the writer.
func (a *Authority) WithOutsideDecisionSelection(ctx context.Context, event executor.RunEvent, source daemonproto.OutsideDecisionSource, commit func(*sql.Conn, string, time.Time) error) error {
	if commit == nil || source.Kind != "adhoc" || source.Admission != nil || event.Kind != executor.OutsideDecisionSelected || event.Validate() != nil {
		return executor.ErrInvalidRunBinding
	}
	s, g := a.store, a.grant
	if s.quarantined.Load() {
		return continuityFailure()
	}
	if err := a.bound(ctx, g.Run.Lease); err != nil {
		return err
	}
	fingerprint, err := daemonproto.AdhocLeaseFingerprint(s.authorityID, g.Run.Lease.Token, g.Run.Lease.Generation)
	if err != nil {
		return err
	}
	p := source
	if p.RunID != g.Run.RunID || p.Attempt != g.Run.Attempt || p.ExecutionID != g.OwnerID || p.EntityRef != g.TaskRef || p.LeaseGeneration != g.Run.Lease.Generation || p.LeaseReferenceDigest != fingerprint || event.RunID != g.Run.RunID || event.Attempt != g.Run.Attempt || event.LeaseGeneration != g.Run.Lease.Generation {
		return executor.ErrInvalidRunBinding
	}
	predicate, args, err := s.identity(g)
	if err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(conn *sql.Conn) error {
			// Sample only after BEGIN IMMEDIATE, never through Store.check's separate
			// connection. RequestRevocation and Fence serialize with this exact writer.
			now := s.now().UTC()
			var expires string
			err := conn.QueryRowContext(ctx, "SELECT expires_at FROM adhoc_grants WHERE "+predicate+currentEpoch+" AND state='active'", args...).Scan(&expires)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return loss(g, executor.LeaseLossRenewalRefused, ErrConflict)
				}
				return err
			}
			expiry, err := timefmt.Parse(expires)
			if err != nil {
				return err
			}
			if !now.Before(expiry) {
				return loss(g, executor.LeaseLossExpired, nil)
			}
			return commit(conn, s.authorityID, now)
		})
	})
}
