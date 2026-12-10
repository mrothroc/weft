package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.SchedulerDispatchStore = (*SQLiteStore)(nil)

func (t *txStore) validateSchedulerSelection(ctx context.Context, p daemonproto.SchedulerDispatchSelection, preparation string, at time.Time) error {
	if !daemonproto.ValidSchedulerDispatchSelection(p) {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	h, err := dispatchCurrentAuthority(ctx, t, executionAuthority(p.Source))
	if err != nil {
		return err
	}
	var occurrence string
	if err = t.tx.QueryRowContext(ctx, "SELECT COALESCE(occurrence_id,'') FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?", p.Source.TaskID).Scan(&occurrence); err != nil {
		return err
	}
	if occurrence != p.Origin.OccurrenceID {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	return t.requireActiveSchedulerExceptPreparation(ctx, h, at, preparation)
}

// Retained transfer evidence describes the original grant even after the
// current task head rotates. It never confers fresh mutation authority.
func schedulerSourceTransferred(ctx context.Context, q querier, source daemonproto.SchedulerAcquisition) (found bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT receipt FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND effect_kind='scheduler_transfer' AND json_extract(binding,'$.task_id')=? AND json_extract(receipt,'$.source.acquisition_id')=?`, source.TaskID, source.AcquisitionID)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		receipt, err := daemonproto.DecodeSchedulerDispatchTransferReceipt(raw)
		if err != nil {
			return false, err
		}
		found = found || receipt.Source == source
	}
	return found, rows.Err()
}

func (s *SQLiteStore) TransferSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchTransferParams, now func() time.Time, release func(storage.Store) error) (out daemonproto.SchedulerDispatchTransferResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeSchedulerDispatchTransferParams(raw); err != nil {
		return out, err
	}
	if p.Preparation != nil {
		reservation, e := s.reserveSchedulerDispatchSession(ctx, *p.Preparation)
		if e != nil {
			return out, e
		}
		return daemonproto.SchedulerDispatchTransferResult{Version: 1, Preparation: &reservation}, nil
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if err := dispatchReservationWriter(ctx, t.tx, p.Origin.ProviderNamespace); err != nil {
			return err
		}
		// Check the source fence before any retained-receipt lookup. Consumed
		// initial authority cannot become valid again through idempotent replay.
		h, e := dispatchCurrentAuthority(ctx, t, executionAuthority(p.Source))
		if e != nil {
			return e
		}
		var request []byte
		if e = t.tx.QueryRowContext(ctx, "SELECT request FROM dispatch_session_reservations WHERE preparation_id=? AND reservation_kind='work_session'", p.Target.Binding.PreparationID).Scan(&request); e != nil {
			return e
		}
		reservation, e := decodeDispatchReservation(request)
		if e != nil {
			return e
		}
		selection := daemonproto.SchedulerDispatchSelection{Origin: p.Origin, Source: p.Source}
		if reservation.Scheduler == nil || *reservation.Scheduler != selection {
			return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
		}
		if e = t.validateSchedulerSelection(ctx, selection, p.Target.Binding.PreparationID, now().UTC()); e != nil {
			return e
		}
		target, e := t.openDispatchLifecycle(ctx, p.Target)
		if e != nil {
			return e
		}
		candidate, e := readDispatchHead(ctx, t.tx, p.Target.Binding)
		if e != nil {
			return e
		}
		if candidate.phase != "open" || candidate.ownsTask {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if e = t.requireActiveSchedulerExceptPreparation(ctx, h, now().UTC(), p.Target.Binding.PreparationID); e != nil {
			return e
		}
		if e = t.withExecutionProof(h, "release", func() error { return release(t) }); e != nil {
			return e
		}
		if e = t.closeExecutionSession(ctx, h); e != nil {
			return e
		}
		if _, e = t.tx.ExecContext(ctx, "UPDATE dispatch_lifecycle_handles SET phase='released',holder_kind='none' WHERE authority_kind='task_execution' AND task_id=?", p.Source.TaskID); e != nil {
			return e
		}
		receipt := daemonproto.SchedulerDispatchTransferReceipt{Version: 1, Origin: p.Origin, Source: p.Source, Binding: p.Target.Binding, EffectID: p.EffectID, CommandDigest: p.CommandDigest, AcknowledgedAt: now().UTC()}
		body, e := json.Marshal(receipt)
		if e != nil {
			return e
		}
		if _, e = daemonproto.DecodeSchedulerDispatchTransferReceipt(body); e != nil {
			return e
		}
		authority := submissionAuthority(p.Target.Binding, target.Handle, p.Origin.ProviderNamespace)
		if e = putAuthorityReceipt(ctx, t, authority, p.Target.Binding.RunID, "scheduler_transfer", "scheduler_transfer", p.EffectID, p.CommandDigest, "", formatTime(receipt.AcknowledgedAt), body); e != nil {
			return e
		}
		if _, e = t.tx.ExecContext(ctx, "UPDATE dispatch_lifecycle_handles SET owns_task=1,scheduler_settled=0,scheduler_origin=? WHERE authority_kind='submission' AND run_id=?", body, p.Target.Binding.RunID); e != nil {
			return e
		}
		out = daemonproto.SchedulerDispatchTransferResult{Version: 1, Target: target, Receipt: receipt}
		return nil
	})
	return out, err
}
