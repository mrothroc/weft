package poolstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

type GrantIdentity struct {
	RunID           string
	Attempt         uint64
	Generation      int64
	LeaseToken      string
	WorkerID        string
	SessionInstance string
}

type Grant struct {
	GrantIdentity
	LeasedAt  string
	ExpiresAt string
	RetiredAt string
}

type AcquireRequest struct {
	RunID           string
	WorkerID        string
	SessionInstance string
	OperationKey    string
	TTL             time.Duration
}

const grantColumns = `run_id,attempt,generation,lease_token,worker_id,session_instance,
	leased_at,expires_at,COALESCE(retired_at,'')`

func (s *Store) Acquire(ctx context.Context, req AcquireRequest) (Grant, error) {
	if !validText(req.RunID, req.WorkerID, req.SessionInstance, req.OperationKey) || req.TTL <= 0 {
		return Grant{}, fmt.Errorf("%w: acquire requires run, worker, session, operation key and positive TTL", ErrInvalid)
	}
	var grant Grant
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		now := s.now()
		at := timefmt.Format(now)
		rowKey, status, err := leaseRun(ctx, conn, req.RunID)
		if err != nil {
			return err
		}
		if err := requireLegacyRun(ctx, conn, rowKey); err != nil {
			return err
		}
		op, err := newOperation(rowKey, "acquire", req.OperationKey, req)
		if err != nil {
			return err
		}
		replay, found, err := loadReceipt[Grant](ctx, conn, op)
		if err != nil {
			return err
		}
		if found {
			grant = replay
			return requireLiveGrant(ctx, conn, replay.GrantIdentity, at)
		}
		grant, err = offerGrant(ctx, conn, rowKey, req, status, now)
		if err != nil {
			return err
		}
		return op.settle(ctx, conn, grant.Generation, at, grant)
	})
	if err != nil {
		return Grant{}, err
	}
	return grant, nil
}

func offerGrant(ctx context.Context, conn *sql.Conn, rowKey string, req AcquireRequest, status string, now time.Time) (Grant, error) {
	at := timefmt.Format(now)
	attempt, generation, err := nextGrant(ctx, conn, req.RunID, status, at)
	if err != nil {
		return Grant{}, err
	}
	grant := Grant{
		GrantIdentity: GrantIdentity{
			RunID: req.RunID, Attempt: attempt, Generation: generation, LeaseToken: rand.Text(),
			WorkerID: req.WorkerID, SessionInstance: req.SessionInstance,
		},
		LeasedAt: at, ExpiresAt: timefmt.Format(now.Add(req.TTL)),
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO pool_grants
		(run_id,attempt,generation,lease_token,worker_id,session_instance,leased_at,expires_at)
		VALUES (?,?,?,?,?,?,?,?)`, grant.RunID, grant.Attempt, grant.Generation, grant.LeaseToken,
		grant.WorkerID, grant.SessionInstance, grant.LeasedAt, grant.ExpiresAt); err != nil {
		return Grant{}, err
	}
	_, err = conn.ExecContext(ctx, `UPDATE pool_runs SET status='leased' WHERE row_key=?`, rowKey)
	return grant, err
}

// nextGrant retires an expired current grant before allocating new counters.
// If a later write fails, the surrounding transaction rolls retirement back.
func nextGrant(ctx context.Context, conn *sql.Conn, runID, status, now string) (attempt uint64, generation int64, err error) {
	switch status {
	case "pending":
	case "leased":
		result, err := conn.ExecContext(ctx, `UPDATE pool_grants SET retired_at=?
			WHERE run_id=? AND retired_at IS NULL AND expires_at<=?`, now, runID, now)
		if err != nil {
			return 0, 0, err
		}
		retired, err := result.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		if retired != 1 {
			return 0, 0, ErrUnavailable
		}
	default:
		return 0, 0, ErrUnavailable
	}

	err = conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(attempt),0)+1,COALESCE(MAX(generation),0)+1
		FROM pool_grants WHERE run_id=?`, runID).Scan(&attempt, &generation)
	return attempt, generation, err
}

func leaseRun(ctx context.Context, conn *sql.Conn, runID string) (rowKey, status string, err error) {
	err = conn.QueryRowContext(ctx, `SELECT row_key,status FROM pool_runs WHERE run_id=?`, runID).Scan(&rowKey, &status)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return rowKey, status, err
}

// A retired grant or mismatched credential cannot authorize a new mutation.
const exactCurrentGrant = `g.run_id=? AND g.attempt=? AND g.generation=? AND g.lease_token=?
	AND g.worker_id=? AND g.session_instance=? AND g.retired_at IS NULL`

func (id GrantIdentity) args() []any {
	return []any{id.RunID, id.Attempt, id.Generation, id.LeaseToken, id.WorkerID, id.SessionInstance}
}

func requireLiveGrant(ctx context.Context, conn *sql.Conn, id GrantIdentity, now string) error {
	var expired bool
	err := conn.QueryRowContext(ctx, `SELECT g.expires_at<=? FROM pool_grants g JOIN pool_runs r ON r.run_id=g.run_id
		WHERE `+exactCurrentGrant+` AND r.status='leased'
		AND NOT EXISTS (SELECT 1 FROM pool_operations o WHERE o.run_row=r.row_key AND o.generation=g.generation
			AND o.kind IN ('decline','lease-loss','lease-drained'))
		AND NOT EXISTS (SELECT 1 FROM pool_workers w JOIN pool_operations closed ON closed.run_row=w.row_key
			WHERE w.worker_id=g.worker_id AND w.session_instance=g.session_instance AND closed.kind='worker-close')`,
		append([]any{now}, id.args()...)...).Scan(&expired)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStaleGrant
	}
	if err != nil {
		return err
	}
	if expired {
		return ErrExpired
	}
	return nil
}

func requireLegacyRun(ctx context.Context, conn *sql.Conn, rowKey string) error {
	var blocked bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pool_operations o WHERE o.run_row=pool_runs.row_key AND o.kind='routing')
		OR `+taskEffectPending+` FROM pool_runs WHERE row_key=?`, rowKey).Scan(&blocked)
	if err == nil && blocked {
		return ErrUnavailable
	}
	return err
}

func (s *Store) GetGrant(ctx context.Context, runID string, generation int64) (Grant, error) {
	var grant Grant
	err := s.db.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM pool_grants WHERE run_id=? AND generation=?`,
		runID, generation).Scan(&grant.RunID, &grant.Attempt, &grant.Generation, &grant.LeaseToken, &grant.WorkerID,
		&grant.SessionInstance, &grant.LeasedAt, &grant.ExpiresAt, &grant.RetiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	return grant, nil
}

func validText(fields ...string) bool {
	for _, field := range fields {
		if field == "" || !utf8.ValidString(field) {
			return false
		}
	}
	return true
}

type RenewRequest struct {
	GrantIdentity
	OperationKey string
	TTL          time.Duration
	// Session carries the authenticated fleet caller separately from the grant.
	Session *WorkerSession `json:",omitempty"`
}

type Renewal struct {
	GrantIdentity
	RenewedAt string
	ExpiresAt string
}

func (id GrantIdentity) valid() bool {
	return id.Attempt > 0 && id.Generation > 0 &&
		validText(id.RunID, id.LeaseToken, id.WorkerID, id.SessionInstance)
}

func (s *Store) Renew(ctx context.Context, req RenewRequest) (Renewal, error) {
	if !req.valid() || !validText(req.OperationKey) || req.TTL <= 0 {
		return Renewal{}, fmt.Errorf("%w: renew requires full grant identity, operation key and positive TTL", ErrInvalid)
	}
	if req.Session != nil && req.Session.ProjectRoot != s.root {
		return Renewal{}, ErrStaleGrant
	}
	var renewal Renewal
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		rowKey, _, err := leaseRun(ctx, conn, req.RunID)
		if err != nil {
			return err
		}
		if err := requireLegacyRun(ctx, conn, rowKey); err != nil {
			return err
		}
		renewal, err = renewGrant(ctx, conn, rowKey, req, s.now())
		return err
	})
	if err != nil {
		return Renewal{}, err
	}
	return renewal, nil
}

func (s *Store) RenewExecution(ctx context.Context, ref ExecutionRef, key string, ttl time.Duration) (Renewal, error) {
	if !validText(key) || ttl <= 0 {
		return Renewal{}, ErrInvalid
	}
	var renewal Renewal
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, ref)
		if err != nil {
			return err
		}
		renewal, err = renewGrant(ctx, conn, offer.Run.RowKey, RenewRequest{
			GrantIdentity: offer.Grant.GrantIdentity, OperationKey: key, TTL: ttl,
		}, s.now())
		return err
	})
	if err != nil {
		return Renewal{}, err
	}
	// The actual lease credential is private to the store.
	renewal.LeaseToken = ref.Binding.Lease.Token
	return renewal, nil
}

func renewGrant(ctx context.Context, conn *sql.Conn, rowKey string, req RenewRequest, now time.Time) (Renewal, error) {
	if req.Session != nil && (req.Session.WorkerID != req.WorkerID || req.Session.SessionInstance != req.SessionInstance) {
		return Renewal{}, ErrStaleGrant
	}
	if err := checkFleetRenewal(ctx, conn, req.GrantIdentity); err != nil {
		return Renewal{}, err
	}
	at := timefmt.Format(now)
	op, err := newOperation(rowKey, "renew", req.OperationKey, req)
	if err != nil {
		return Renewal{}, err
	}
	replay, found, err := loadReceipt[Renewal](ctx, conn, op)
	if err != nil {
		return Renewal{}, err
	}
	if err := requireLiveGrant(ctx, conn, req.GrantIdentity, at); err != nil {
		return Renewal{}, err
	}
	if found {
		return replay, nil
	}
	renewal := Renewal{GrantIdentity: req.GrantIdentity, RenewedAt: at, ExpiresAt: timefmt.Format(now.Add(req.TTL))}
	if err := conn.QueryRowContext(ctx, `UPDATE pool_grants SET expires_at=? WHERE run_id=? AND generation=?
		RETURNING expires_at`, renewal.ExpiresAt, req.RunID, req.Generation).Scan(&renewal.ExpiresAt); err != nil {
		return Renewal{}, err
	}
	return renewal, op.settle(ctx, conn, req.Generation, at, renewal)
}

func (s *Store) AckExecution(ctx context.Context, ref ExecutionRef) error {
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, ref)
		if err != nil {
			return err
		}
		at := timefmt.Format(s.now())
		if err := requireLiveGrant(ctx, conn, offer.Grant.GrantIdentity, at); err != nil {
			return err
		}
		op, err := grantOperation(offer, "ack", offer.ExecutionID)
		if err != nil {
			return err
		}
		if _, found, err := loadReceipt[bool](ctx, conn, op); err != nil || found {
			return err
		}
		if err := requireNoPendingEffect(ctx, conn, offer.Run.RowKey); err != nil {
			return err
		}
		return op.settle(ctx, conn, offer.Grant.Generation, at, true)
	})
}

func (s *Store) Decline(ctx context.Context, ref ExecutionRef) error {
	return s.retireOffer(ctx, AbortRequest{ExecutionRef: ref}, "decline")
}

type AbortRequest struct {
	ExecutionRef
	OperationKey string
	Operation    *OperationRequest
	Resolution   OperationResult
}

func (s *Store) Abort(ctx context.Context, req AbortRequest) error {
	if !validText(req.OperationKey) || (req.Operation != nil &&
		req.Resolution.State != OperationRefused && req.Resolution.State != OperationCancelled) {
		return ErrInvalid
	}
	return s.retireOffer(ctx, req, "abort")
}

func (s *Store) retireOffer(ctx context.Context, req AbortRequest, kind string) error {
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, req.ExecutionRef)
		if err != nil {
			return err
		}
		req.Binding = req.Binding.Canonical()
		op, err := grantOperation(offer, kind, req)
		if err != nil {
			return err
		}
		_, found, err := loadReceipt[bool](ctx, conn, op)
		if err != nil || (found && kind == "abort") {
			return err
		}
		current, entered, err := grantEntry(ctx, conn, offer)
		if err != nil {
			return err
		}
		if !current || offer.Run.Status != "leased" {
			return ErrStaleGrant
		}
		if found {
			return nil
		}
		if entered {
			return ErrConflict
		}
		at := timefmt.Format(s.now())
		if req.Operation != nil {
			ref := req.Operation.Execution
			if req.Operation.RowKey != offer.Run.RowKey || ref == nil ||
				ref.WorkerSession != req.WorkerSession || !ref.Binding.Equal(req.Binding) {
				return ErrConflict
			}
			effect, err := coordinatedOperation(*req.Operation)
			if err != nil {
				return err
			}
			if _, err := settleOperation(ctx, conn, effect, req.Resolution, at); err != nil {
				return err
			}
		}
		if err := requireNoPendingEffect(ctx, conn, offer.Run.RowKey); err != nil {
			return err
		}
		// Decline leaves the shortened expiry visible until the next offer
		// retires it. Abort immediately retires the offer and returns it to pending.
		if err := expireExecution(ctx, conn, offer, at, kind == "abort"); err != nil {
			return err
		}
		return op.settle(ctx, conn, offer.Grant.Generation, at, true)
	})
}

func grantOperation(offer Offer, kind string, req any) (operation, error) {
	return newOperation(offer.Run.RowKey, kind, strconv.FormatInt(offer.Grant.Generation, 10), req)
}

func grantEntry(ctx context.Context, conn *sql.Conn, offer Offer) (current, entered bool, err error) {
	err = conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_grants g WHERE `+exactCurrentGrant+`),
		EXISTS(SELECT 1 FROM pool_operations WHERE run_row=? AND generation=? AND kind IN ('ack','terminal-hold'))`,
		append(offer.Grant.args(), offer.Run.RowKey, offer.Grant.Generation)...).Scan(&current, &entered)
	return current, entered, err
}

func expireExecution(ctx context.Context, conn *sql.Conn, offer Offer, at string, retire bool) error {
	result, err := conn.ExecContext(ctx, `UPDATE pool_grants AS g SET expires_at=MIN(expires_at,?),
		retired_at=CASE WHEN ? THEN ? ELSE retired_at END WHERE `+exactCurrentGrant,
		append([]any{at, retire, at}, offer.Grant.args()...)...)
	if err := requireChanged(result, err, ErrStaleGrant); err != nil {
		return err
	}
	if retire && offer.Run.Status == "leased" {
		_, err := conn.ExecContext(ctx, `UPDATE pool_runs SET status='pending' WHERE row_key=? AND status='leased'`, offer.Run.RowKey)
		return err
	}
	return nil
}

func pendingEffect(ctx context.Context, conn *sql.Conn, rowKey string) (bool, error) {
	var pending bool
	err := conn.QueryRowContext(ctx, `SELECT `+taskEffectPending+` FROM pool_runs WHERE row_key=?`, rowKey).Scan(&pending)
	return pending, err
}

func requireNoPendingEffect(ctx context.Context, conn *sql.Conn, rowKey string) error {
	pending, err := pendingEffect(ctx, conn, rowKey)
	if err == nil && pending {
		return ErrUnavailable
	}
	return err
}

// RecordLoss fences the reported acquisition. Entered work retains capacity
// and cannot be reoffered until the store receives explicit drain evidence.
func (s *Store) RecordLoss(ctx context.Context, ref ExecutionRef, reason executor.LeaseLossReason, drain executor.DrainEvidence) error {
	if !validText(string(reason)) {
		return ErrInvalid
	}
	proven := drainProven(drain)
	if drain.State != "unknown" && !proven {
		return ErrInvalid
	}
	kind := "lease-loss"
	if proven {
		kind = "lease-drained"
	}
	waiting := false
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		waiting = false
		offer, err := s.resolveExecution(ctx, conn, ref)
		if err != nil {
			return err
		}
		op, err := grantOperation(offer, kind, struct {
			Reason executor.LeaseLossReason
			Drain  executor.DrainEvidence
		}{reason, drain})
		if err != nil {
			return err
		}
		_, found, err := loadReceipt[bool](ctx, conn, op)
		if err != nil {
			return err
		}
		current, entered, err := grantEntry(ctx, conn, offer)
		if err != nil || !current {
			return err
		}
		at := timefmt.Format(s.now())
		retire := proven || !entered
		if retire {
			pending, err := pendingEffect(ctx, conn, offer.Run.RowKey)
			if err != nil {
				return err
			}
			// Fence immediately. A proven drain can free capacity only
			// after exact settlement of the outstanding owner effect.
			waiting, retire = pending, !pending
		}
		if err := expireExecution(ctx, conn, offer, at, retire); err != nil {
			return err
		}
		if err := recordLossHold(ctx, conn, offer, drain, entered, retire, at); err != nil {
			return err
		}
		if found {
			return nil
		}
		return op.settle(ctx, conn, offer.Grant.Generation, at, true)
	})
	if err == nil && waiting {
		return ErrUnavailable
	}
	return err
}

func drainProven(drain executor.DrainEvidence) bool {
	if drain.State != "proven_drained" {
		return false
	}
	if len(drain.Evidence) == 0 {
		return drain.Reason == executor.DrainReasonNoEngineLaunch
	}
	for _, proc := range drain.Evidence {
		if !proc.DrainKnown || (!proc.Joined && !proc.NotStarted) {
			return false
		}
	}
	return true
}
