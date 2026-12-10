package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (s *SQLiteStore) SchedulerLifecycleContract(ctx context.Context) (daemonproto.SchedulerLifecycleContractResult, error) {
	ns, err := queueDedupNamespace(ctx, s.db)
	return daemonproto.SchedulerLifecycleContractResult{Version: 1, Contract: daemonproto.SchedulerLifecycleContract, ProviderNamespace: ns, LeaseIdentity: "token-generation-v1", Receipts: "atomic-effect-v1", Progress: "acquisition-bound-v1", Retention: "authority-lifetime"}, err
}

func (t *txStore) executionHead(ctx context.Context, task string) (dispatchAuthorityHead, error) {
	var ns string
	if err := t.tx.QueryRowContext(ctx, `SELECT provider_namespace FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?`, task).Scan(&ns); err != nil {
		return dispatchAuthorityHead{}, err
	}
	return readDispatchAuthority(ctx, t.tx, dispatchAuthority{kind: "task_execution", authority: ns, scope: "task_execution", operation: task})
}

func (t *txStore) publishExecutionHead(ctx context.Context, task, root, actor, holder string, expiry *time.Time) (daemonproto.SchedulerAcquisition, error) {
	ns, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return daemonproto.SchedulerAcquisition{}, err
	}
	_, err = t.executionHead(ctx, task)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return daemonproto.SchedulerAcquisition{}, err
	}
	exists := err == nil
	advance, guard, args := leaseGenerationAdvance("generation", math.MaxInt64)
	a := daemonproto.SchedulerAcquisition{AcquisitionID: uuid.NewString(), TaskID: task, RepoRoot: root, ProviderNamespace: ns, Lease: daemonproto.SchedulerLeaseRef{Token: uuid.NewString(), Generation: "1"}}
	b := executionAuthority(a)
	digest, err := daemonproto.DispatchRequestDigest(b.binding)
	if err != nil {
		return a, err
	}
	claimed, err := t.GetTask(ctx, task)
	if err != nil {
		return a, err
	}
	if claimed.ClaimedAt == nil || claimed.ClaimedBy != actor {
		return a, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	var deadline any
	if expiry != nil {
		deadline = formatTime(*expiry)
	}
	if !exists {
		_, err = t.tx.ExecContext(ctx, `INSERT INTO dispatch_lifecycle_handles(authority_kind,authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,provider_namespace,task_id,phase,updated_at,acquisition_id,expires_at,holder_kind,claimant,claimed_at) VALUES('task_execution',?,?,?,?,?,?,?,?,?,?,'active',?,?,?,?,?,?)`, ns, "task_execution", task, int64(1), a.AcquisitionID, a.Lease.Token, b.binding, digest, ns, task, formatTime(time.Now()), a.AcquisitionID, deadline, holder, actor, formatTime(*claimed.ClaimedAt))
	} else {
		values := []any{a.AcquisitionID, a.Lease.Token, b.binding, digest, formatTime(time.Now()), a.AcquisitionID, deadline, holder, actor, formatTime(*claimed.ClaimedAt), task}
		values = append(values, args...)
		var generation int64
		err = t.tx.QueryRowContext(ctx, `UPDATE dispatch_lifecycle_handles SET `+advance+`,claim_id=?,handle_token=?,binding=?,binding_digest=?,phase='active',updated_at=?,acquisition_id=?,expires_at=?,session_id=NULL,holder_kind=?,claimant=?,claimed_at=? WHERE authority_kind='task_execution' AND task_id=? AND `+guard+` RETURNING generation`, values...).Scan(&generation)
		if errors.Is(err, sql.ErrNoRows) {
			err = lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		if err == nil {
			a.Lease.Generation = strconv.FormatInt(generation, 10)
		}
	}
	return a, err
}

func (s *SQLiteStore) GrantSchedulerAcquisition(ctx context.Context, task, root, actor string, ttl time.Duration, now func() time.Time, claim func(storage.Store) error) (out daemonproto.SchedulerAcquisition, expiry time.Time, err error) {
	if ttl <= 0 || now == nil {
		return out, expiry, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, expiry, e = store.(*txStore).grantSchedulerAcquisition(ctx, task, root, actor, ttl, now, claim)
		return e
	})
	return out, expiry, err
}
func (t *txStore) grantSchedulerAcquisition(ctx context.Context, task, root, actor string, ttl time.Duration, now func() time.Time, claim func(storage.Store) error) (out daemonproto.SchedulerAcquisition, expiry time.Time, err error) {
	err = func() error {
		if err := dispatchReservationWriter(ctx, t.tx, ""); err != nil {
			return err
		}
		h, e := t.executionHead(ctx, task)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if e == nil && h.holder != "none" {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		// Use the same competing-hold query as submission mutation/acceptance.
		holds, e := competingDispatchTaskHolds(ctx, t.tx, task, dispatchAuthority{kind: "task_execution"})
		if e != nil {
			return e
		}
		if holds != 0 {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		h.dispatchAuthority = dispatchAuthority{kind: "task_execution", operation: task}
		if e = t.withExecutionProof(h, "grant", func() error { return claim(t) }); e != nil {
			return e
		}
		expiry = now().UTC().Add(ttl)
		if !daemonproto.ValidSchedulerExpiry(expiry) {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		out, e = t.publishExecutionHead(ctx, task, root, actor, "scheduler", &expiry)
		return e
	}()
	return out, expiry, err
}

func schedulerLive(h dispatchAuthorityHead, now time.Time) bool {
	deadline, err := timefmt.Parse(h.expiry)
	return err == nil && h.holder == "scheduler" && h.phase == "active" && now.Before(deadline)
}
func (t *txStore) requireActiveScheduler(ctx context.Context, h dispatchAuthorityHead, at time.Time) error {
	return t.requireActiveSchedulerExceptPreparation(ctx, h, at, "")
}
func (t *txStore) requireActiveSchedulerExceptPreparation(ctx context.Context, h dispatchAuthorityHead, at time.Time, preparation string) error {
	if !schedulerLive(h, at) {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	if err := t.validateExecutionClaim(ctx, h); err != nil {
		return err
	}
	holds, err := competingDispatchTaskHoldsExceptPreparation(ctx, t.tx, h.operation, h.dispatchAuthority, preparation)
	if err != nil {
		return err
	}
	if holds != 0 {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return nil
}
func (s *SQLiteStore) WithSchedulerDiagnostic(ctx context.Context, a daemonproto.SchedulerAcquisition, now func() time.Time, fn func(storage.Store) error) error {
	if !daemonproto.ValidSchedulerAcquisition(a) {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	return s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		h, err := dispatchCurrentAuthority(ctx, t, executionAuthority(a))
		if err != nil {
			return err
		}
		if err = t.requireActiveScheduler(ctx, h, now().UTC()); err != nil {
			return err
		}
		return t.withExecutionProof(h, "diagnostic", func() error { return fn(t) })
	})
}

func (t *txStore) withExecutionProof(h dispatchAuthorityHead, operation string, fn func() error) error {
	prior := t.dispatchMutation
	t.dispatchMutation = &dispatchMutationProof{authority: &h.dispatchAuthority, operation: operation}
	defer func() { t.dispatchMutation = prior }()
	return fn()
}

func (t *txStore) validateExecutionClaim(ctx context.Context, h dispatchAuthorityHead) error {
	task, err := t.GetTask(ctx, h.operation)
	if err != nil {
		return err
	}
	if task.ClaimedAt == nil || task.ClaimedBy != h.claimant || formatTime(*task.ClaimedAt) != h.claimedAt {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	return nil
}

func (s *SQLiteStore) ApplySchedulerLifecycle(ctx context.Context, p daemonproto.SchedulerLifecycleApplyParams, now func() time.Time, mutate func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error) (out daemonproto.SchedulerLifecycleApplyResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeSchedulerLifecycleApplyParams(raw); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		a := executionAuthority(p.Acquisition)
		h, e := dispatchCurrentAuthority(ctx, t, a)
		if e != nil {
			return e
		}
		slot := p.Command.Kind + ":" + p.EffectID
		terminal := p.Command.Kind == "complete" || p.Command.Kind == "fail" || p.Command.Kind == "escalate"
		if terminal {
			slot = "terminal"
		}
		replay, e := dispatchReceiptReplay(ctx, t, a, p.Acquisition.AcquisitionID, slot, p.EffectID, p.CommandDigest)
		if e != nil {
			return e
		}
		if replay != nil {
			r, e := daemonproto.DecodeSchedulerLifecycleReceipt(replay)
			if e != nil {
				return e
			}
			if h.phase != "settled" && !schedulerLive(h, now().UTC()) {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
			}
			if h.phase == "settled" && !terminal {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
			}
			out = daemonproto.SchedulerLifecycleApplyResult{Version: 1, Acquisition: p.Acquisition, Receipt: r}
			return nil
		}
		if e = t.requireActiveScheduler(ctx, h, now().UTC()); e != nil {
			return e
		}
		r := daemonproto.SchedulerLifecycleReceipt{Version: 1, AcquisitionID: p.Acquisition.AcquisitionID, TaskID: p.Acquisition.TaskID, ProviderNamespace: p.Acquisition.ProviderNamespace, EffectID: p.EffectID, CommandDigest: p.CommandDigest, AppliedGeneration: p.Acquisition.Lease.Generation, Kind: p.Command.Kind, Result: "applied", AcknowledgedAt: now().UTC()}
		if e = t.withExecutionProof(h, p.Command.Kind, func() error {
			if p.Command.Kind == "session_begin" && h.session != "" {
				r.SessionID = &h.session
			}
			return mutate(t, &r)
		}); e != nil {
			return e
		}
		if r.SessionID != nil {
			if h.session != "" && h.session != *r.SessionID {
				return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
			}
			if _, e = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET session_id=? WHERE authority_kind='task_execution' AND task_id=?`, *r.SessionID, p.Acquisition.TaskID); e != nil {
				return e
			}
		}
		if terminal {
			if e = t.closeExecutionSession(ctx, h); e != nil {
				return e
			}
			if _, e = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET phase='settled',holder_kind='none' WHERE authority_kind='task_execution' AND task_id=?`, p.Acquisition.TaskID); e != nil {
				return e
			}
		}
		encoded, e := json.Marshal(r)
		if e != nil {
			return e
		}
		if e = putAuthorityReceipt(ctx, t, a, p.Acquisition.AcquisitionID, slot, r.Kind, r.EffectID, r.CommandDigest, "", formatTime(r.AcknowledgedAt), encoded); e != nil {
			return e
		}
		out = daemonproto.SchedulerLifecycleApplyResult{Version: 1, Acquisition: p.Acquisition, Receipt: r}
		return nil
	})
	return out, err
}

func (t *txStore) closeExecutionSession(ctx context.Context, h dispatchAuthorityHead) error {
	if h.session == "" {
		return nil
	}
	session, err := t.GetWorkSession(ctx, h.session)
	if err != nil {
		return err
	}
	if session.Status != model.WorkSessionStatusActive {
		return nil
	}
	return t.withExecutionProof(h, "session_end", func() error {
		_, e := t.EndWorkSession(ctx, h.session, model.EndWorkSession{Status: model.WorkSessionStatusEnded})
		return e
	})
}

// UpdateSchedulerAcquisition is the lease adapter of the same current-head
// owner. Ack is receipt bookkeeping; conditional revocation is not Ack.
func (s *SQLiteStore) UpdateSchedulerAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, operation string, by time.Duration, now func() time.Time, release func(storage.Store) error) (expiry time.Time, err error) {
	if !daemonproto.ValidSchedulerAcquisition(a) {
		return expiry, lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		expiry, e = store.(*txStore).updateSchedulerAcquisition(ctx, a, operation, by, now, release)
		return e
	})
	return expiry, err
}
func (t *txStore) updateSchedulerAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, operation string, by time.Duration, now func() time.Time, release func(storage.Store) error) (expiry time.Time, err error) {
	err = func() error {
		h, e := dispatchCurrentAuthority(ctx, t, executionAuthority(a))
		if e != nil {
			return e
		}
		if operation == daemonproto.MethodSchedulerAck {
			var n int
			if e = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='task_execution' AND acquisition_id=? AND effect_slot='terminal'`, a.AcquisitionID).Scan(&n); e != nil {
				return e
			}
			if h.phase != "settled" || n != 1 {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			return nil
		}
		if operation == daemonproto.MethodSchedulerExtend {
			if by <= 0 {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			preparation := ""
			var raw []byte
			e = t.tx.QueryRowContext(ctx, `SELECT preparation_id,request FROM dispatch_session_reservations WHERE reservation_kind='work_session' AND task_id=? AND repo_root=? AND provider_namespace=? AND state IN ('reserved','bound')`, a.TaskID, a.RepoRoot, a.ProviderNamespace).Scan(&preparation, &raw)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if e == nil {
				reserved, err := decodeDispatchReservation(raw)
				if err != nil {
					return err
				}
				// Only this exact source's preparation is its own hold.
				// Foreign/older preparations continue through the common fence.
				if reserved.Scheduler == nil || reserved.Scheduler.Source != a || reserved.PreparationID != preparation {
					preparation = ""
				}
			}
			if e = t.requireActiveSchedulerExceptPreparation(ctx, h, now().UTC(), preparation); e != nil {
				return e
			}
			deadline, e := timefmt.Parse(h.expiry)
			if e != nil {
				return e
			}
			expiry = deadline.Add(by)
			if !daemonproto.ValidSchedulerExpiry(expiry) {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			_, e = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET expires_at=? WHERE authority_kind='task_execution' AND task_id=?`, formatTime(expiry), a.TaskID)
			return e
		}
		if operation != daemonproto.MethodSchedulerNack && operation != daemonproto.MethodSchedulerLeaseLost && operation != "recover" {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		if h.phase == "released" && h.holder == "none" {
			return nil
		}
		if h.holder != "scheduler" || h.phase == "settled" {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if operation != "recover" {
			if e = t.requireActiveScheduler(ctx, h, now().UTC()); e != nil {
				return e
			}
		} else {
			deadline, e := timefmt.Parse(h.expiry)
			if e != nil || !daemonproto.ValidSchedulerExpiry(deadline) {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			if h.phase == "active" && now().UTC().Before(deadline) {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			holds, e := competingDispatchTaskHolds(ctx, t.tx, a.TaskID, h.dispatchAuthority)
			if e != nil {
				return e
			}
			if holds != 0 {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		if e = t.withExecutionProof(h, "release", func() error { return release(t) }); e != nil {
			return e
		}
		if e = t.closeExecutionSession(ctx, h); e != nil {
			return e
		}
		_, e = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET phase='released',holder_kind='none' WHERE authority_kind='task_execution' AND task_id=?`, a.TaskID)
		return e
	}()
	return expiry, err
}
