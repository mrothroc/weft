package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Both closed authority variants enter this owner. No adapter compares a
// bearer, performs receipt deduplication, or inserts evidence independently.
type dispatchAuthority struct {
	kind, authority, scope, operation, namespace string
	binding                                      []byte
	handle                                       daemonproto.DispatchLifecycleHandle
}
type dispatchAuthorityHead struct {
	dispatchAuthority
	phase, holder, acquisition, expiry, session, claimant, claimedAt string
	owns                                                             bool
}

func submissionAuthority(b daemonproto.DispatchLifecycleBinding, h daemonproto.DispatchLifecycleHandle, ns string) dispatchAuthority {
	raw, _ := json.Marshal(b)
	return dispatchAuthority{"submission", b.AuthorityID, b.Scope, b.AdmissionKey, ns, raw, h}
}
func executionAuthority(a daemonproto.SchedulerAcquisition) dispatchAuthority {
	public := a
	public.Lease.Token = ""
	public.Lease.Generation = ""
	public.AcquisitionID = ""
	raw, _ := json.Marshal(public)
	return dispatchAuthority{"task_execution", a.ProviderNamespace, "task_execution", a.TaskID, a.ProviderNamespace, raw, daemonproto.DispatchLifecycleHandle{Generation: a.Lease.Generation, ClaimID: a.AcquisitionID, Token: a.Lease.Token}}
}
func readDispatchAuthority(ctx context.Context, q querier, a dispatchAuthority) (h dispatchAuthorityHead, err error) {
	h.dispatchAuthority = a
	var gen int64
	var acq, expiry, session, claimant, claimed sql.NullString
	err = q.QueryRowContext(ctx, `SELECT binding,generation,claim_id,handle_token,provider_namespace,phase,owns_task,holder_kind,acquisition_id,expires_at,session_id,claimant,claimed_at FROM dispatch_lifecycle_handles WHERE authority_kind=? AND authority_id=? AND authority_scope=? AND operation_key=?`, a.kind, a.authority, a.scope, a.operation).Scan(&h.binding, &gen, &h.handle.ClaimID, &h.handle.Token, &h.namespace, &h.phase, &h.owns, &h.holder, &acq, &expiry, &session, &claimant, &claimed)
	h.handle.Generation = strconv.FormatInt(gen, 10)
	h.acquisition, h.expiry, h.session, h.claimant, h.claimedAt = acq.String, expiry.String, session.String, claimant.String, claimed.String
	return h, err
}
func dispatchCurrentAuthority(ctx context.Context, t *txStore, a dispatchAuthority) (dispatchAuthorityHead, error) {
	if err := dispatchReservationWriter(ctx, t.tx, a.namespace); err != nil {
		return dispatchAuthorityHead{}, err
	}
	h, err := readDispatchAuthority(ctx, t.tx, a)
	if errors.Is(err, sql.ErrNoRows) {
		return h, lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	if err != nil {
		return h, err
	}
	// Current authority must be checked before receipt lookup, even on replay.
	if !bytes.Equal(h.binding, a.binding) || h.handle != a.handle || h.namespace != a.namespace {
		return h, lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	return h, nil
}

func dispatchReceiptReplay(ctx context.Context, t *txStore, a dispatchAuthority, subject, slot, effect, digest string) (json.RawMessage, error) {
	// In the inactive native composition, settlement and lifecycle effects
	// share the retained identity namespace in both directions, including replay.
	if t.decisionMode {
		var used int
		if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM decision_settlement_receipts WHERE effect_id=?`, effect).Scan(&used); err != nil {
			return nil, err
		}
		if used != 0 {
			return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
	}
	var raw []byte
	var priorEffect, priorDigest string
	err := t.tx.QueryRowContext(ctx, `SELECT receipt,effect_id,command_digest FROM dispatch_lifecycle_receipts WHERE authority_kind=? AND authority_id=? AND authority_scope=? AND operation_key=? AND subject_id=? AND effect_slot=?`, a.kind, a.authority, a.scope, a.operation, subject, slot).Scan(&raw, &priorEffect, &priorDigest)
	if err == nil {
		if priorEffect != effect || priorDigest != digest {
			return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		return raw, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var collision int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_id=?`, effect).Scan(&collision); err != nil {
		return nil, err
	}
	if collision != 0 {
		return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return nil, nil
}

func putAuthorityReceipt(ctx context.Context, t *txStore, a dispatchAuthority, subject, slot, kind, effect, digest, request, ack string, raw []byte) error {
	var run, acquisition any
	switch a.kind {
	case "submission":
		switch kind {
		case "scheduler_transfer":
			if _, err := daemonproto.DecodeSchedulerDispatchTransferReceipt(raw); err != nil {
				return err
			}
		case "scheduler_feedback":
			if _, err := daemonproto.DecodeSchedulerDispatchFeedbackReceipt(raw); err != nil {
				return err
			}
		case "scheduler_cancel":
			if _, err := daemonproto.DecodeSchedulerDispatchCancelResult(raw); err != nil {
				return err
			}
		default:
			if _, err := daemonproto.DecodeDispatchLifecycleReceipt(raw); err != nil {
				return err
			}
		}
		run = subject
	case "task_execution":
		if kind == "scheduler_cancel" {
			if _, err := daemonproto.DecodeSchedulerDispatchCancelResult(raw); err != nil {
				return err
			}
		} else if _, err := daemonproto.DecodeSchedulerLifecycleReceipt(raw); err != nil {
			return err
		}
		acquisition = subject
	default:
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	gen, err := parseDispatchGeneration(a.handle.Generation)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO dispatch_lifecycle_receipts(authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, a.kind, a.authority, a.scope, a.operation, run, acquisition, subject, slot, kind, effect, digest, gen, a.binding, request, raw, ack)
	if err == nil && a.kind == "submission" && (kind == "scheduler_feedback" || kind == "scheduler_cancel") {
		// This is an indexed discovery projection of the retained receipt, not new
		// authority. Publish it in the receipt's existing transaction, never later.
		result, e := t.tx.ExecContext(ctx, "UPDATE dispatch_lifecycle_handles SET scheduler_settled=1 WHERE authority_kind='submission' AND authority_id=? AND authority_scope=? AND operation_key=? AND run_id=?", a.authority, a.scope, a.operation, subject)
		if e != nil {
			return e
		}
		if e = requireRowsAffected(result, "settle scheduler discovery", lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)); e != nil {
			return e
		}
	}

	return err
}
