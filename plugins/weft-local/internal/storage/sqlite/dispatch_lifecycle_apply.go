package sqlite

import (
	"context"
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (s *SQLiteStore) ApplyDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams, mutate func(storage.Store) error) (out daemonproto.DispatchLifecycleApplyResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeDispatchLifecycleApplyParams(raw); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).applyDispatchLifecycle(ctx, p, mutate)
		return e
	})
	return out, err
}
func (t *txStore) applyDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams, mutate func(storage.Store) error) (out daemonproto.DispatchLifecycleApplyResult, err error) {
	h, err := dispatchCurrent(ctx, t, daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: p.Binding, Handle: p.Handle, ExpectedProviderNamespace: p.ExpectedProviderNamespace})
	if err != nil {
		return out, err
	}
	if _, err = t.decisionBinding(ctx, p.Binding); err != nil {
		return out, err
	}
	authority := submissionAuthority(p.Binding, p.Handle, p.ExpectedProviderNamespace)
	replay, err := dispatchReceiptReplay(ctx, t, authority, p.Binding.RunID, p.Command.Kind, p.EffectID, p.CommandDigest)
	if err != nil {
		return out, err
	}
	if replay != nil {
		r, e := daemonproto.DecodeDispatchLifecycleReceipt(replay)
		return daemonproto.DispatchLifecycleApplyResult{Version: 1, Binding: p.Binding, Handle: p.Handle, ProviderNamespace: h.namespace, Receipt: r}, e
	}
	snapshot, err := t.dispatchSnapshot(ctx, h)
	if err != nil {
		return out, err
	}
	found := map[string]bool{}
	for _, r := range snapshot.Receipts {
		found[r.Kind] = true
	}
	r := daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: p.Binding, EffectID: p.EffectID, Kind: p.Command.Kind, CommandDigest: p.CommandDigest, AppliedGeneration: p.Handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC(), RequestDigest: ""}
	phase, owns := h.phase, h.ownsTask
	switch p.Command.Kind {
	case "seal_rejected":
		if h.phase != "open" {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		if snapshot.schedulerTransfer != nil {
			// Selection already released its claim. Seal this exact pending
			// submission against delayed acceptance before relinquishing its hold.
			// Never use this arm for a reopened redispatch or an accepted queue row.
			task, e := t.GetTask(ctx, p.Binding.TaskID)
			if e != nil {
				return out, e
			}
			var queued int
			if e = t.tx.QueryRowContext(ctx, "SELECT count(*) FROM task_queue WHERE run_id=? OR admission_key=?", p.Binding.RunID, p.Binding.ProviderAdmissionKey).Scan(&queued); e != nil {
				return out, e
			}
			holds, e := competingDispatchTaskHolds(ctx, t.tx, p.Binding.TaskID, authority)
			if e != nil {
				return out, e
			}
			if !h.ownsTask || found["reopen"] || queued != 0 || holds != 0 || task.ClaimedBy != "" || task.LockedBy != "" {
				return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			owns = false
		}
		phase = "rejecting"
	case "reopen", "restore":
		if mutate == nil {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
		}
		if p.Command.Actor == nil || *p.Command.Actor != hostproto.RedispatchClaimant {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		if err = t.dispatchTaskMutation(ctx, p, h, found, mutate); err != nil {
			return out, err
		}
		owns = p.Command.Kind == "reopen"
	case "abandon":
		if h.phase != "rejecting" || h.ownsTask || found["reopen"] && !found["restore"] {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		reservation, _, e := readDispatchReservation(ctx, t.tx, p.Binding.PreparationID)
		if e != nil || reservation.State != "bound" || reservation.SessionID != p.Binding.SessionID || reservation.RunID == nil || *reservation.RunID != p.Binding.RunID {
			return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
		}
		session, e := t.GetWorkSession(ctx, p.Binding.SessionID)
		if e != nil || session.Status != model.WorkSessionStatusActive || session.TaskID != p.Binding.TaskID || session.RepoRoot != p.Binding.RepoRoot {
			return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
		}
		_, err = t.tx.ExecContext(ctx, `UPDATE dispatch_session_reservations SET state='abandoned',abandon_effect_id=?,updated_at=? WHERE preparation_id=? AND state='bound' AND run_id=?`, p.EffectID, formatTime(r.AcknowledgedAt), p.Binding.PreparationID, p.Binding.RunID)
		if err != nil {
			return out, err
		}
		if _, err = t.EndWorkSession(ctx, p.Binding.SessionID, model.EndWorkSession{Status: model.WorkSessionStatusAbandoned, Metadata: map[string]string{"terminal_reason": "submission_abandoned"}}); err != nil {
			return out, err
		}
		r.SessionClosure = &daemonproto.DispatchSessionClosure{SessionID: p.Binding.SessionID, PreparationID: p.Binding.PreparationID, RunID: p.Binding.RunID, PreviousStatus: "active", Status: "abandoned"}
		if err = t.releaseDecisionClaim(ctx, p.Binding.PreparationID); err != nil {
			return out, err
		}
		phase = "rejected"
	default:
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	if err = putDispatchReceipt(ctx, t, p.Binding, r); err != nil {
		return out, err
	}
	if _, err = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET phase=?,owns_task=?,updated_at=? WHERE authority_kind='submission' AND authority_id=? AND authority_scope=? AND operation_key=?`, phase, owns, formatTime(r.AcknowledgedAt), p.Binding.AuthorityID, p.Binding.Scope, p.Binding.AdmissionKey); err != nil {
		return out, err
	}
	return daemonproto.DispatchLifecycleApplyResult{Version: 1, Binding: p.Binding, Handle: p.Handle, ProviderNamespace: h.namespace, Receipt: r}, nil
}
func putDispatchReceipt(ctx context.Context, t *txStore, b daemonproto.DispatchLifecycleBinding, r daemonproto.DispatchLifecycleReceipt) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	a := submissionAuthority(b, daemonproto.DispatchLifecycleHandle{Generation: r.AppliedGeneration}, "")
	return putAuthorityReceipt(ctx, t, a, b.RunID, r.Kind, r.Kind, r.EffectID, r.CommandDigest, r.RequestDigest, formatTime(r.AcknowledgedAt), raw)
}
