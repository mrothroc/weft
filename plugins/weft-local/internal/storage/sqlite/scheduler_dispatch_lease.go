package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func readSchedulerLeaseReservation(ctx context.Context, q querier, p daemonproto.SchedulerLeaseParams) (out daemonproto.SchedulerLeaseResult, err error) {
	var kind, digest string
	var request, receipt []byte
	err = q.QueryRowContext(ctx, "SELECT reservation_kind,request_digest,request,scheduler_receipt FROM dispatch_session_reservations WHERE preparation_id=?", p.ReservationID).Scan(&kind, &digest, &request, &receipt)
	if err != nil {
		return out, err
	}
	if kind != "scheduler_lease" || digest != p.RequestDigest {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	original, e := daemonproto.DecodeSchedulerLeaseParams(request)
	if e != nil {
		return out, e
	}
	original.Action = p.Action
	if !reflect.DeepEqual(original, p) {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return daemonproto.DecodeSchedulerLeaseResult(receipt)
}
func (t *txStore) schedulerLeaseDisposition(ctx context.Context, out daemonproto.SchedulerLeaseResult, at time.Time) (daemonproto.SchedulerLeaseResult, error) {
	if out.State != "granted" {
		return out, nil
	}
	transferred, err := schedulerSourceTransferred(ctx, t.tx, out.Grant.Acquisition)
	if err != nil {
		return out, err
	}
	if transferred {
		out.GrantState = "transferred"
		return out, nil
	}
	h, err := t.executionHead(ctx, out.Grant.Item.Key)
	if errors.Is(err, sql.ErrNoRows) {
		out.GrantState = "released"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	original := out.Grant.Acquisition
	if h.handle.ClaimID != original.AcquisitionID || h.handle.Token != original.Lease.Token || h.handle.Generation != original.Lease.Generation || h.holder != "scheduler" || h.phase == "released" || h.phase == "settled" {
		out.GrantState = "released"
	} else if h.phase == "revoked" {
		out.GrantState = "recovery"
	} else if !schedulerLive(h, at) {
		// Expiry removes authority; it is not evidence that the old task claim or
		// session has already been recovered and released.
		out.GrantState = "expired"
	}
	return out, nil
}

// ResolveSchedulerLease uses the existing reservation writer for BOTH acquire
// and resolve. Its R fence is checked before any selection or Claim callback.
func (s *SQLiteStore) ResolveSchedulerLease(ctx context.Context, p daemonproto.SchedulerLeaseParams, actor string, ttl time.Duration, now func() time.Time, selectWork func(storage.Store) (daemonproto.WorkItem, error), claim func(storage.Store, daemonproto.WorkItem) error) (out daemonproto.SchedulerLeaseResult, err error) {
	raw, e := json.Marshal(p)
	if e != nil {
		return out, e
	}
	p, e = daemonproto.DecodeSchedulerLeaseParams(raw)
	if e != nil {
		return out, e
	}
	if p.Version != 2 || p.RepoRoot != s.WorkflowProjectRoot() || now == nil || ttl <= 0 || actor == "" {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if e := dispatchReservationWriter(ctx, t.tx, p.ProviderNamespace); e != nil {
			return e
		}
		var e error
		out, e = readSchedulerLeaseReservation(ctx, t.tx, p)
		if e == nil {
			out, e = t.schedulerLeaseDisposition(ctx, out, now().UTC())
			return e
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		out = daemonproto.SchedulerLeaseResult{Version: 2, ReservationID: p.ReservationID, ProviderNamespace: p.ProviderNamespace, RepoRoot: p.RepoRoot, ProducerID: p.ProducerID, RequestDigest: p.RequestDigest, State: "sealed_no_grant", ReceiptID: uuid.NewString(), AcknowledgedAt: now().UTC(), Reason: "resolved_before_grant"}
		var task any
		if p.Action == "acquire" {
			if selectWork == nil || claim == nil {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			for {
				item, e := selectWork(t)
				if e != nil {
					return e
				}
				out.Reason = "no_work"
				if item.Key == "" {
					break
				}
				// Reuse the common competing-authority rules before Claim. A foreign
				// preparation is not no work for the rest of this frontier window.
				head, headErr := t.executionHead(ctx, item.Key)
				if headErr != nil && !errors.Is(headErr, sql.ErrNoRows) {
					return headErr
				}
				if headErr == nil && head.holder != "none" {
					continue
				}
				holds, holdErr := competingDispatchTaskHolds(ctx, t.tx, item.Key, dispatchAuthority{kind: "task_execution"})
				if holdErr != nil {
					return holdErr
				}
				if holds != 0 {
					continue
				}
				{
					previous, e := t.GetTask(ctx, item.Key)
					if e != nil {
						return e
					}
					var occurrence string
					// Source cancellation ends an occurrence before any submission exists.
					// Keep its receipt intact for exact cancellation replay, but never reuse O.
					e = t.tx.QueryRowContext(ctx, `SELECT COALESCE(execution.occurrence_id,'')
 FROM dispatch_lifecycle_handles execution
 WHERE execution.authority_kind='task_execution' AND execution.task_id=? AND execution.phase IN ('released','revoked')
 AND NOT EXISTS (
  SELECT 1 FROM dispatch_lifecycle_handles submission JOIN dispatch_lifecycle_receipts receipt
   ON receipt.authority_kind='submission' AND receipt.run_id=submission.run_id
  WHERE submission.authority_kind='submission' AND submission.task_id=execution.task_id
   AND ((receipt.effect_kind='scheduler_feedback' AND json_extract(submission.scheduler_origin,'$.origin.occurrence_id')=execution.occurrence_id)
    OR (receipt.effect_kind='scheduler_cancel' AND json_extract(receipt.receipt,'$.origin.occurrence_id')=execution.occurrence_id)))
 AND NOT EXISTS (
  SELECT 1 FROM dispatch_lifecycle_receipts cancellation
  WHERE cancellation.authority_kind='task_execution' AND cancellation.authority_id=execution.authority_id
   AND cancellation.authority_scope=execution.authority_scope AND cancellation.operation_key=execution.operation_key
   AND cancellation.subject_id=execution.acquisition_id AND cancellation.effect_kind='scheduler_cancel'
   AND json_extract(cancellation.receipt,'$.origin.occurrence_id')=execution.occurrence_id)`, item.Key).Scan(&occurrence)
					if e != nil && !errors.Is(e, sql.ErrNoRows) {
						return e
					}
					if occurrence == "" {
						occurrence = uuid.NewString()
					}
					// Persist policy input before Claim changes status. The provider, rather
					// than the host, interprets this cursor during dispatch preparation.
					policy, e := json.Marshal(struct {
						Status    string    `json:"status"`
						UpdatedAt time.Time `json:"updated_at"`
					}{string(previous.Status), previous.UpdatedAt})
					if e != nil {
						return e
					}
					a, expiry, e := t.grantSchedulerAcquisition(ctx, item.Key, p.RepoRoot, actor, ttl, now, func(tx storage.Store) error { return claim(tx, item) })
					if e != nil {
						return e
					}
					var attempt int
					if e = t.tx.QueryRowContext(ctx, "SELECT count(*)+1 FROM dispatch_session_reservations WHERE reservation_kind='scheduler_lease' AND task_id=? AND state='granted'", item.Key).Scan(&attempt); e != nil {
						return e
					}
					key, e := daemonproto.SchedulerAdmissionKey(p.ProviderNamespace, p.RepoRoot, item.Key, occurrence)
					if e != nil {
						return e
					}
					out.State = "granted"
					out.Reason = ""
					out.OccurrenceID = occurrence
					out.AdmissionKey = key
					out.GrantState = "payload_pending"
					out.Grant = &daemonproto.SchedulerWorkLease{Version: 1, Acquisition: a, LeaseToken: a.Lease.Token, Item: item, ExpiresAt: expiry, Attempt: attempt}
					task = item.Key
					if _, e = t.tx.ExecContext(ctx, "UPDATE dispatch_lifecycle_handles SET occurrence_id=?,occurrence_policy=? WHERE authority_kind='task_execution' AND task_id=? AND acquisition_id=?", occurrence, policy, item.Key, a.AcquisitionID); e != nil {
						return e
					}
				}
				break
			}

		}
		receipt, e := json.Marshal(out)
		if e != nil {
			return e
		}
		if _, e = daemonproto.DecodeSchedulerLeaseResult(receipt); e != nil {
			return e
		}
		_, e = t.tx.ExecContext(ctx, `INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,task_id,repo_root,reservation_kind,state,scheduler_receipt,created_at,updated_at) VALUES(?,?,?,?,?,?,'scheduler_lease',?,?,?,?)`, p.ReservationID, p.RequestDigest, raw, p.ProviderNamespace, task, p.RepoRoot, out.State, receipt, formatTime(out.AcknowledgedAt), formatTime(out.AcknowledgedAt))
		if e != nil {
			return e
		}
		// Keep the activation witness outside the reservation table, atomically
		// with its first receipt. Repair must never recreate lost seals as empty.
		_, e = t.tx.ExecContext(ctx, "INSERT INTO _weft_meta(key,value) VALUES('scheduler_reservation_history','1') ON CONFLICT(key) DO NOTHING")
		return e
	})
	return out, err
}

// PublishSchedulerLeasePayload can complete only the original still-live
// capture. Lost/expired/transferred acquisitions cannot publish ready work.
func (s *SQLiteStore) PublishSchedulerLeasePayload(ctx context.Context, p daemonproto.SchedulerLeaseParams, lease daemonproto.SchedulerWorkLease, now func() time.Time) (out daemonproto.SchedulerLeaseResult, err error) {
	raw, e := json.Marshal(lease)
	if e != nil {
		return out, e
	}
	if _, e = daemonproto.DecodeSchedulerWorkLease(raw); e != nil {
		return out, e
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if e := dispatchReservationWriter(ctx, t.tx, p.ProviderNamespace); e != nil {
			return e
		}
		var e error
		out, e = readSchedulerLeaseReservation(ctx, t.tx, p)
		if e != nil {
			return e
		}
		if out.State != "granted" || out.Grant == nil {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		original := *out.Grant
		original.Item.Payload = lease.Item.Payload
		original.Item.Metadata = lease.Item.Metadata
		if !reflect.DeepEqual(original, lease) {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		h, e := dispatchCurrentAuthority(ctx, t, executionAuthority(lease.Acquisition))
		if e != nil {
			return e
		}
		if e = t.requireActiveScheduler(ctx, h, now().UTC()); e != nil {
			return e
		}
		if out.GrantState == "ready" {
			if !reflect.DeepEqual(*out.Grant, lease) {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			return nil
		}
		out.Grant = &lease
		out.GrantState = "ready"
		receipt, e := json.Marshal(out)
		if e != nil {
			return e
		}
		if _, e = daemonproto.DecodeSchedulerLeaseResult(receipt); e != nil {
			return e
		}
		_, e = t.tx.ExecContext(ctx, "UPDATE dispatch_session_reservations SET scheduler_receipt=?,updated_at=? WHERE preparation_id=? AND reservation_kind='scheduler_lease' AND state='granted'", receipt, formatTime(now().UTC()), p.ReservationID)
		return e
	})
	return out, err
}
