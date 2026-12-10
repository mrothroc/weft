package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (s *SQLiteStore) CancelSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchCancelParams, now func() time.Time, mutate func(storage.Store) error) (out daemonproto.SchedulerDispatchCancelResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeSchedulerDispatchCancelParams(raw); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if err := dispatchReservationWriter(ctx, t.tx, p.Origin.ProviderNamespace); err != nil {
			return err
		}
		out = daemonproto.SchedulerDispatchCancelResult{Version: 1, Origin: p.Origin, EffectID: p.EffectID, CommandDigest: p.CommandDigest, Result: "applied", AcknowledgedAt: now().UTC()}
		if p.Source != nil {
			a := executionAuthority(*p.Source)
			h, e := dispatchCurrentAuthority(ctx, t, a)
			if e != nil {
				return e
			}
			var occurrence string
			if e = t.tx.QueryRowContext(ctx, "SELECT COALESCE(occurrence_id,'') FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?", p.Origin.WorkKey).Scan(&occurrence); e != nil {
				return e
			}
			if occurrence != p.Origin.OccurrenceID {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
			}
			prior, e := dispatchReceiptReplay(ctx, t, a, p.Source.AcquisitionID, "scheduler_cancel:"+p.EffectID, p.EffectID, p.CommandDigest)
			if e != nil {
				return e
			}
			if prior != nil {
				out, e = daemonproto.DecodeSchedulerDispatchCancelResult(prior)
				return e
			}
			if e = t.requireActiveScheduler(ctx, h, now().UTC()); e != nil {
				return e
			}
			if e = t.withExecutionProof(h, "release", func() error { return mutate(t) }); e != nil {
				return e
			}
			if e = t.closeExecutionSession(ctx, h); e != nil {
				return e
			}
			if _, e = t.tx.ExecContext(ctx, "UPDATE dispatch_lifecycle_handles SET phase='released',holder_kind='none' WHERE authority_kind='task_execution' AND task_id=?", p.Origin.WorkKey); e != nil {
				return e
			}
			body, e := json.Marshal(out)
			if e != nil {
				return e
			}
			return putAuthorityReceipt(ctx, t, a, p.Source.AcquisitionID, "scheduler_cancel:"+p.EffectID, "scheduler_cancel", p.EffectID, p.CommandDigest, "", formatTime(out.AcknowledgedAt), body)
		}
		h, e := dispatchCurrent(ctx, t, *p.Target)
		if e != nil {
			return e
		}
		snapshot, e := t.dispatchSnapshot(ctx, h)
		if e != nil {
			return e
		}
		if snapshot.schedulerTransfer == nil {
			// The published reservation is the source of the exact selection. Reading
			// it does not steal the owner's preparation or rotate either authority.
			var request []byte
			if e = t.tx.QueryRowContext(ctx, "SELECT request FROM dispatch_session_reservations WHERE preparation_id=? AND reservation_kind='work_session'", h.binding.PreparationID).Scan(&request); e != nil {
				return e
			}
			reservation, e := decodeDispatchReservation(request)
			if e != nil {
				return e
			}
			if reservation.Scheduler == nil || reservation.Scheduler.Origin != p.Origin {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
			}
			source, e := dispatchCurrentAuthority(ctx, t, executionAuthority(reservation.Scheduler.Source))
			if e != nil {
				return e
			}
			a := submissionAuthority(h.binding, h.handle, h.namespace)
			prior, e := dispatchReceiptReplay(ctx, t, a, h.binding.RunID, "scheduler_cancel", p.EffectID, p.CommandDigest)
			if e != nil {
				return e
			}
			if prior != nil {
				out, e = daemonproto.DecodeSchedulerDispatchCancelResult(prior)
				return e
			}
			if e = t.validateSchedulerSelection(ctx, *reservation.Scheduler, h.binding.PreparationID, now().UTC()); e != nil {
				return e
			}
			for _, kind := range []string{"seal_rejected", "abandon"} {
				command := daemonproto.DispatchLifecycleCommand{Kind: kind}
				digest, e := daemonproto.DispatchLifecycleCommandDigest(h.binding, command)
				if e != nil {
					return e
				}
				if _, e = t.applyDispatchLifecycle(ctx, daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: h.binding, Handle: h.handle, ExpectedProviderNamespace: h.namespace, EffectID: p.EffectID + ":" + kind, CommandDigest: digest, Command: command}, nil); e != nil {
					return e
				}
			}
			if e = t.withExecutionProof(source, "release", func() error { return mutate(t) }); e != nil {
				return e
			}
			if e = t.closeExecutionSession(ctx, source); e != nil {
				return e
			}
			if _, e = t.tx.ExecContext(ctx, "UPDATE dispatch_lifecycle_handles SET phase='released',holder_kind='none',occurrence_id=NULL WHERE authority_kind='task_execution' AND task_id=?", p.Origin.WorkKey); e != nil {
				return e
			}
			body, e := json.Marshal(out)
			if e != nil {
				return e
			}
			return putAuthorityReceipt(ctx, t, a, h.binding.RunID, "scheduler_cancel", "scheduler_cancel", p.EffectID, p.CommandDigest, "", formatTime(out.AcknowledgedAt), body)
		}
		if snapshot.schedulerTransfer == nil || snapshot.schedulerTransfer.Origin != p.Origin {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if _, e = dispatchCurrentAuthority(ctx, t, executionAuthority(snapshot.schedulerTransfer.Source)); e != nil {
			return e
		}
		a := submissionAuthority(h.binding, h.handle, h.namespace)
		// Refuse a newer occurrence/foreign holder before looking up this command's
		// old receipt. A cancellation receipt never lends authority to a successor.
		var competing int
		if e = t.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM task_queue WHERE task_id=? AND status IN ('pending','leased') AND run_id<>?)+(SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=? AND authority_kind='task_execution' AND holder_kind<>'none')+(SELECT count(*) FROM adhoc_task_guards WHERE task_id=?)`, p.Origin.WorkKey, h.binding.RunID, p.Origin.WorkKey, p.Origin.WorkKey).Scan(&competing); e != nil {
			return e
		}
		if competing != 0 {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		prior, e := dispatchReceiptReplay(ctx, t, a, h.binding.RunID, "scheduler_cancel", p.EffectID, p.CommandDigest)
		if e != nil {
			return e
		}
		if prior != nil {
			out, e = daemonproto.DecodeSchedulerDispatchCancelResult(prior)
			return e
		}
		var id, status, owner string
		var generation int64
		queueRoot := storage.CanonicalQueueRoot(h.binding.RepoRoot)
		e = t.tx.QueryRowContext(ctx, "SELECT id,status,COALESCE(leased_by,''),lease_generation FROM task_queue WHERE run_id=? AND admission_key=? AND task_id=? AND weft_queue_root_matches(project_root, ?)", h.binding.RunID, h.binding.ProviderAdmissionKey, h.binding.TaskID, queueRoot).Scan(&id, &status, &owner, &generation)
		if errors.Is(e, sql.ErrNoRows) {
			if h.phase != "open" {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			for _, kind := range []string{"seal_rejected", "abandon"} {
				command := daemonproto.DispatchLifecycleCommand{Kind: kind}
				digest, e := daemonproto.DispatchLifecycleCommandDigest(h.binding, command)
				if e != nil {
					return e
				}
				if _, e = t.applyDispatchLifecycle(ctx, daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: h.binding, Handle: h.handle, ExpectedProviderNamespace: h.namespace, EffectID: p.EffectID + ":" + kind, CommandDigest: digest, Command: command}, nil); e != nil {
					return e
				}
			}
		} else if e != nil {
			return e
		} else if status == "completed" || status == "failed" {
			out.Result = "already_settled"
		} else {
			if status != "pending" && status != "leased" {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			held := false
			if status == "leased" {
				held, e = t.PreserveUnknownGrantDebt(ctx, id, out.AcknowledgedAt)
				if e != nil {
					return e
				}
			}
			lock, e := ReadCompletionLock(ctx, t, h.binding.TaskID)
			if e != nil {
				return e
			}
			task, e := t.GetTask(ctx, h.binding.TaskID)
			if e != nil {
				return e
			}
			if lock != nil && !held {
				want, e := CompletionLockFor(task.ID, owner, queueRoot, executor.LeaseRef{Token: id, Generation: strconv.FormatInt(generation, 10)})
				if e != nil {
					return e
				}
				actual := *lock
				actual.Root = storage.CanonicalQueueRoot(actual.Root)
				if actual != want {
					return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
				}
				if e = ClearCompletionLock(ctx, t, *lock, true, false); e != nil {
					return e
				}
			} else if lock == nil && task.LockedBy != "" {
				return &LegacyCompletionLockError{task.ID, task.LockedBy}
			}
			advance, guard, args := leaseGenerationAdvance("lease_generation", math.MaxInt64)
			values := []any{formatTime(out.AcknowledgedAt), id, generation, status}
			values = append(values, args...)
			result, e := t.tx.ExecContext(ctx, `UPDATE task_queue SET status='failed',terminal_at=?,lease_expires_at=NULL,`+advance+` WHERE id=? AND lease_generation=? AND status=? AND `+guard, values...)
			if e != nil {
				return e
			}
			n, e := result.RowsAffected()
			if e != nil {
				return e
			}
			if n != 1 {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
			}
			if held {
				if _, e = t.tx.ExecContext(ctx, "UPDATE worker_process_holds SET retirement_generation=? WHERE queue_id=? AND lease_generation=? AND capacity_state='held'", generation+1, id, generation); e != nil {
					return e
				}
			}
		}
		if out.Result == "applied" {
			t.dispatchMutation = &dispatchMutationProof{binding: h.binding, handle: h.handle}
			e = mutate(t)
			t.dispatchMutation = nil
			if e != nil {
				return e
			}
			session, e := t.GetWorkSession(ctx, h.binding.SessionID)
			if e != nil {
				return e
			}
			if session.Status == model.WorkSessionStatusActive {
				if _, e = t.EndWorkSession(ctx, session.ID, model.EndWorkSession{Status: model.WorkSessionStatusCancelled, Metadata: map[string]string{"terminal_reason": "cancelled", "lease_loss_reason": string(executor.LeaseLossCancelled)}}); e != nil {
					return e
				}
			}
		}
		body, e := json.Marshal(out)
		if e != nil {
			return e
		}
		return putAuthorityReceipt(ctx, t, a, h.binding.RunID, "scheduler_cancel", "scheduler_cancel", p.EffectID, p.CommandDigest, "", formatTime(out.AcknowledgedAt), body)
	})
	return out, err
}
