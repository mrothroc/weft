package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
)

func (s *Store) identity(g Grant) (string, []any, error) {
	if err := g.Run.Validate(); err != nil {
		return "", nil, err
	}
	generation, err := strconv.ParseInt(g.Run.Lease.Generation, 10, 64)
	if err != nil || generation <= 0 || strconv.FormatInt(generation, 10) != g.Run.Lease.Generation || g.Run.Attempt > uint64(maxCounter) || g.OwnerID == "" || g.AuthorityID != s.authorityID || g.Run.Placement != "adhoc" || !filepath.IsAbs(g.SourceRoot) || filepath.Clean(g.SourceRoot) != g.SourceRoot || g.TTL <= 0 || g.Cadence <= 0 {
		return "", nil, executor.ErrInvalidRunBinding
	}
	predicate := `lease_token=? AND authority_id=? AND run_id=? AND attempt=? AND generation=? AND owner_id=? AND source_root=? AND COALESCE(task_ref,'')=? AND ttl_ns=? AND cadence_ns=? AND EXISTS (SELECT 1 FROM dispatch_admissions a WHERE a.run_id=adhoc_grants.run_id AND a.placement=? AND a.dispatched_at=? AND COALESCE(a.predecessor_run_id,'')=?)`
	args := []any{g.Run.Lease.Token, g.AuthorityID, g.Run.RunID, int64(g.Run.Attempt), generation, g.OwnerID, g.SourceRoot, g.TaskRef, int64(g.TTL), int64(g.Cadence), g.Run.Placement, timefmt.Format(g.Run.DispatchedAt), g.Run.PredecessorRunID}
	return predicate, args, nil
}

const currentEpoch = ` AND generation=(SELECT generation_counter FROM adhoc_run_epochs WHERE run_id=adhoc_grants.run_id)`

func loss(g Grant, reason executor.LeaseLossReason, err error) error {
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: g.OwnerID, TaskID: g.TaskRef, Lease: g.Run.Lease, Reason: reason}, Err: err}
}

// Renew is exactly one conditional UPDATE on a healthy acknowledgement. All
// connections, metadata and lock locations were established before this path.
func (s *Store) Renew(ctx context.Context, g Grant) (worker.LeaseRenewal, error) {
	if s.quarantined.Load() {
		return worker.LeaseRenewal{}, loss(g, executor.LeaseLossRenewalUnavailable, continuityFailure())
	}
	predicate, args, err := s.identity(g)
	if err != nil {
		return worker.LeaseRenewal{}, loss(g, executor.LeaseLossRenewalRefused, err)
	}
	var ack worker.LeaseRenewal
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityRenew, store: s, witness: s.continuity, action: func(ctx context.Context, _ continuityHead) error {
		now := s.now().UTC()
		expires := now.Add(g.TTL)
		updateArgs := append([]any{timefmt.Format(expires)}, args...)
		updateArgs = append(updateArgs, timefmt.Format(now))
		var stored string
		err := s.renewal.QueryRowContext(ctx, `UPDATE adhoc_grants SET expires_at=? WHERE `+predicate+currentEpoch+` AND state='active' AND expires_at>? RETURNING expires_at`, updateArgs...).Scan(&stored)
		if err != nil {
			return captureStoreFailure(ctx, err)
		}
		ack = worker.LeaseRenewal{Lease: g.Run.Lease, ServerTime: now, ExpiresAt: expires}
		return nil
	}})
	if err != nil {
		if s.quarantined.Load() {
			return worker.LeaseRenewal{}, loss(g, executor.LeaseLossRenewalUnavailable, err)
		}
		phase := "renewal_update"
		if isContinuityValidationError(err) {
			phase = "authority_read"
		}
		return worker.LeaseRenewal{}, renewalFailure(ctx, g, err, phase)
	}
	return ack, nil
}

func renewalFailure(ctx context.Context, g Grant, err error, phase string) error {
	err = captureStoreFailure(ctx, err)
	class := classifyStoreFailure(ctx, err)
	switch class.kind {
	case "missing":
		if phase == "authority_read" {
			err = errors.Join(ErrConflict, err)
		}
		return loss(g, executor.LeaseLossRenewalRefused, err)
	case "transient":
		return &executor.RenewalTransientError{Binding: g.Binding(), Category: class.category, Phase: phase, Err: err}
	default:
		return loss(g, executor.LeaseLossRenewalUnavailable, err)
	}
}

// RequestRevocation denies new effects promptly. Hard fencing separately waits
// for the native effect gate, allowing an already admitted effect to settle.
func (s *Store) RequestRevocation(ctx context.Context, g Grant) error {
	return s.write(ctx, func(q *sql.Conn) error { return s.revokeGrant(ctx, q, g) })
}

func (s *Store) revokeGrant(ctx context.Context, q *sql.Conn, g Grant) error {
	predicate, args, err := s.identity(g)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE adhoc_grants SET state='revoking' WHERE `+predicate+currentEpoch+` AND state IN ('active','acquiring','settling')`, args...)
	return err
}

// Fence retires this exact grant under the same gate as every physical effect.
// It advances generation independently of attempt; repeated retirement is inert.
func (s *Store) Fence(ctx context.Context, g Grant) error {
	if err := s.RequestRevocation(ctx, g); err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(conn *sql.Conn) error {
			return s.retireGrant(ctx, conn, g)
		})
	})
}

func (s *Store) retireGrant(ctx context.Context, conn *sql.Conn, g Grant) error {
	predicate, args, err := s.identity(g)
	if err != nil {
		return err
	}
	if e := s.unresolvedReferences(ctx, conn, g.Run.Lease.Token); e != nil {
		return e
	}
	var state string
	if e := conn.QueryRowContext(ctx, `SELECT state FROM adhoc_grants WHERE `+predicate, args...).Scan(&state); e != nil {
		return e
	}
	if GrantReleased(state) {
		return nil
	}
	result, e := conn.ExecContext(ctx, `UPDATE adhoc_run_epochs SET generation_counter=generation_counter+1 WHERE run_id=? AND generation_counter=? AND generation_counter<?`, g.Run.RunID, g.Run.Lease.Generation, maxCounter)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrConflict
	}
	_, e = conn.ExecContext(ctx, `UPDATE adhoc_grants SET state='revoked' WHERE `+predicate, args...)
	return e
}

// Mode separates ordinary execution from acquisition and bounded settlement.
type Mode string

const (
	Active    Mode = "active"
	Acquiring Mode = "acquiring"
	Settling  Mode = "settling"
	Recovery  Mode = "recovery"
)

func (s *Store) check(ctx context.Context, g Grant, mode Mode) error {
	_, err := s.checkGrant(ctx, s.db, g, mode)
	return err
}

func (s *Store) checkGrant(ctx context.Context, db rowReader, g Grant, mode Mode) (time.Time, error) {
	predicate, args, err := s.identity(g)
	if err != nil {
		return time.Time{}, err
	}
	var state, expires string
	var current bool
	err = db.QueryRowContext(ctx, `SELECT state,expires_at,generation=(SELECT generation_counter FROM adhoc_run_epochs WHERE run_id=adhoc_grants.run_id) FROM adhoc_grants WHERE `+predicate, args...).Scan(&state, &expires, &current)
	if err != nil {
		return time.Time{}, renewalFailure(ctx, g, err, "authority_read")
	}
	if mode == Recovery {
		if GrantReleased(state) {
			return time.Time{}, nil
		}
		return time.Time{}, ErrConflict
	}
	expiry, err := timefmt.Parse(expires)
	if err != nil {
		return time.Time{}, err
	}
	if !s.now().Before(expiry) {
		return time.Time{}, loss(g, executor.LeaseLossExpired, nil)
	}
	if !current || state != string(mode) || (mode != Active && mode != Acquiring && mode != Settling) {
		return time.Time{}, loss(g, executor.LeaseLossRenewalRefused, ErrConflict)
	}
	return expiry, nil
}

// Authority is a private adapter for an already acquired grant, not a queue.
type Authority struct {
	store *Store
	grant Grant
}

func (s *Store) Authority(g Grant) *Authority { return &Authority{s, g} }
func (a *Authority) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, errors.New("ad hoc authority does not poll")
}
func (a *Authority) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	if err := a.bound(ctx, ref); err != nil {
		return worker.LeaseRenewal{}, err
	}
	return a.store.Renew(ctx, a.grant)
}
func (a *Authority) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	if err := a.bound(ctx, ref); err != nil {
		return err
	}
	return a.store.Fence(ctx, a.grant)
}
func (a *Authority) bound(ctx context.Context, ref executor.LeaseRef) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(a.grant.Binding()) || ref != a.grant.Run.Lease {
		return fmt.Errorf("%w: authority adapter binding", executor.ErrInvalidRunBinding)
	}
	return nil
}

var _ worker.TaskLeaser = (*Authority)(nil)
var _ worker.LeaseRenewer = (*Authority)(nil)
var _ worker.LeaseDecliner = (*Authority)(nil)
