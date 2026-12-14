package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// AcceptDispatch commits the mapped queue row, transfer and receipt together.
// Ingress supplies its payload; the canonical mapper is reused to verify it
// against the complete frozen request before any storage access.
func (s *SQLiteStore) AcceptDispatch(ctx context.Context, raw, payload json.RawMessage) (out hostproto.EnqueueResult, err error) {
	p, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return out, err
	}
	task, err := prepareDispatchAdmission(p, payload)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).acceptDispatch(ctx, p, task)
		return e
	})
	return out, err
}
func prepareDispatchAdmission(p hostproto.EnqueueParams, payload json.RawMessage) (QueueTaskRecord, error) {
	var req dispatch.EnqueueRequest
	options := []jsonstrict.Option{jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)}
	if err := jsonstrict.Decode(p.Request, &req, options...); err != nil {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	// Inventory is mutable admission policy, not historical receipt authority.
	var offered queuepayloadspec.Spec
	if err := jsonstrict.Decode(payload, &offered, options...); err != nil {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	if req.RequiredEngine == "" {
		req.RequiredEngine = offered.RequiredEngine
	}
	spec, err := dispatch.LocalQueueSpecFromRequest(req)
	if err != nil {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	expected, err := queuepayloadspec.Encode(queuepayloadspec.Spec{TaskSpec: spec.TaskSpec, RequiredEngine: spec.RequiredEngine, Contract: spec.Contract, Workflow: spec.Workflow})
	if err != nil {
		return QueueTaskRecord{}, err
	}
	expectedDigest, err := daemonproto.DispatchRequestDigest(expected)
	if err != nil {
		return QueueTaskRecord{}, err
	}
	actualDigest, err := daemonproto.DispatchRequestDigest(payload)
	if err != nil || actualDigest != expectedDigest {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	session, err := dispatchQueuedSessionID(payload)
	if err != nil || session != p.LifecycleBinding.SessionID {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	return QueueTaskRecord{TaskID: spec.TaskID, AdmissionKey: spec.AdmissionKey, Run: spec.Run, ExpectedDedupNamespaceID: p.ExpectedDedupNamespaceID, ProjectRoot: spec.ProjectRoot, RawPayload: payload}, nil
}
func (t *txStore) acceptDispatch(ctx context.Context, p hostproto.EnqueueParams, task QueueTaskRecord, checks ...storage.DispatchAdmissionPolicy) (hostproto.EnqueueResult, error) {
	return t.acceptDispatchOn(ctx, p, task, "", checks...)
}

func (t *txStore) acceptDispatchOn(ctx context.Context, p hostproto.EnqueueParams, task QueueTaskRecord, coreRow string, checks ...storage.DispatchAdmissionPolicy) (out hostproto.EnqueueResult, err error) {
	b, handle := *p.LifecycleBinding, *p.LifecycleHandle
	h, err := dispatchCurrent(ctx, t, daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: b, Handle: handle, ExpectedProviderNamespace: p.ExpectedDedupNamespaceID})
	if err != nil {
		return out, err
	}
	reservation, _, err := readDispatchReservation(ctx, t.tx, b.PreparationID)
	if err != nil || reservation.OwnershipToken != p.SessionOwnershipToken || reservation.SessionID != b.SessionID || reservation.RunID == nil || *reservation.RunID != b.RunID {
		return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	snapshot, err := t.dispatchSnapshot(ctx, h)
	if err != nil {
		return out, err
	}
	var preparationRequest []byte
	if err = t.tx.QueryRowContext(ctx, "SELECT request FROM dispatch_session_reservations WHERE preparation_id=? AND reservation_kind='work_session'", b.PreparationID).Scan(&preparationRequest); err != nil {
		return out, err
	}
	prepared, err := decodeDispatchReservation(preparationRequest)
	if err != nil {
		return out, err
	}
	if selection := prepared.Scheduler; selection != nil {
		transfer := snapshot.schedulerTransfer
		if transfer == nil || transfer.Origin != selection.Origin || transfer.Source != selection.Source || transfer.Binding != b || h.phase == "open" && !h.ownsTask {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
	}
	acceptanceDigest, err := daemonproto.DispatchAcceptanceDigest(b, p.RequestDigest)
	if err != nil {
		return out, err
	}
	replay, err := dispatchReceiptReplay(ctx, t, submissionAuthority(b, handle, p.ExpectedDedupNamespaceID), b.RunID, "acceptance", p.AcceptanceEffectID, acceptanceDigest)
	if err != nil {
		return out, err
	}
	if replay != nil {
		r, e := daemonproto.DecodeDispatchLifecycleReceipt(replay)
		if e != nil {
			return out, e
		}
		if r.RequestDigest != p.RequestDigest || reservation.State != "transferred" {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		if err = t.validateDecisionAcceptance(ctx, b, true); err != nil {
			return out, err
		}
		var adoptedRow string
		err = t.tx.QueryRowContext(ctx, "SELECT row_key FROM dispatch_pool_adoptions WHERE acceptance_effect_id=?", r.EffectID).Scan(&adoptedRow)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if coreRow != adoptedRow {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		return acceptanceResult(p, r), nil
	}
	if err = t.validateDecisionAcceptance(ctx, b, false); err != nil {
		return out, err
	}
	if h.phase != "open" {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	if task.RawPayload == nil {
		task, err = mappedDispatchAdmission(p)
		if err != nil {
			return out, err
		}
	}
	// An old row is not a new-contract receipt and cannot be retrofitted.
	var legacy int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE admission_key=? OR run_id=?`, task.AdmissionKey, task.Run.RunID).Scan(&legacy); err != nil {
		return out, err
	}
	if legacy != 0 {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	facts, err := hostproto.DecodeEnqueueAdmissionFacts(p.Request)
	if err != nil {
		return out, err
	}
	engine, err := dispatch.ResolveLocalEngine(facts.RequiredEngine, p.AvailableExecutors)
	if err != nil {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	var offered queuepayloadspec.Spec
	if err = json.Unmarshal(task.RawPayload, &offered); err != nil || engine != offered.RequiredEngine {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	if err = checkPoolTaskAdmission(ctx, t, p, h, snapshot); err != nil {
		return out, err
	}
	if snapshot.schedulerTransfer != nil {
		if len(checks) != 1 || checks[0] == nil {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
		}
		if _, err = dispatchCurrentAuthority(ctx, t, executionAuthority(snapshot.schedulerTransfer.Source)); err != nil {
			return out, err
		}
		policyTask, e := t.schedulerPolicyTask(ctx, b.TaskID)
		if e != nil {
			return out, e
		}
		if e = checks[0](ctx, t, policyTask); e != nil {
			if !errors.Is(e, model.ErrForbidden) {
				return out, e
			}
			refusal, encodeErr := daemonproto.EncodeDispatchAdmissionPolicyRefusal(daemonproto.DispatchAdmissionPolicyRefusal{ErrorKind: daemonproto.ErrorKindAdmissionPolicyRefused, Reason: "task_state_unavailable", Binding: b, Generation: handle.Generation, ClaimID: handle.ClaimID, AcceptanceEffectID: p.AcceptanceEffectID, RequestDigest: p.RequestDigest})
			if encodeErr != nil {
				return out, encodeErr
			}
			return out, refusal
		}
	}
	if reservation.State != "bound" {
		return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	ws, err := t.GetWorkSession(ctx, b.SessionID)
	if err != nil || ws.Status != model.WorkSessionStatusActive || ws.TaskID != b.TaskID || ws.RepoRoot != b.RepoRoot {
		return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	digest, err := admissionDigest(task)
	if err != nil {
		return out, err
	}
	leaser := &SQLiteTaskLeaser{now: time.Now}
	if coreRow == "" {
		err = leaser.enqueueAdmissionTx(ctx, t.tx, task, digest)
	}
	if err != nil {
		return out, err
	}
	commandDigest, err := daemonproto.DispatchAcceptanceDigest(b, p.RequestDigest)
	if err != nil {
		return out, err
	}
	r := daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: b, EffectID: p.AcceptanceEffectID, Kind: "acceptance", CommandDigest: commandDigest, AppliedGeneration: handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC(), RequestDigest: p.RequestDigest, RunAdmission: &task.Run}
	if err = putDispatchReceipt(ctx, t, b, r); err != nil {
		return out, err
	}
	if coreRow != "" {
		if err := insertPoolAdoption(ctx, t.tx, coreRow, r); err != nil {
			return out, err
		}
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE dispatch_session_reservations SET state='transferred',updated_at=? WHERE preparation_id=? AND session_id=? AND ownership_token=? AND run_id=? AND state='bound'`, formatTime(r.AcknowledgedAt), b.PreparationID, b.SessionID, p.SessionOwnershipToken, b.RunID)
	if err != nil {
		return out, err
	}
	if err = requireRowsAffected(result, "transfer dispatch session", model.ErrConflict); err != nil {
		return out, err
	}
	result, err = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET phase='accepted',owns_task=0,updated_at=? WHERE authority_kind='submission' AND authority_id=? AND authority_scope=? AND operation_key=? AND run_id=? AND phase='open'`, formatTime(r.AcknowledgedAt), b.AuthorityID, b.Scope, b.AdmissionKey, b.RunID)
	if err != nil {
		return out, err
	}
	if err = requireRowsAffected(result, "accept dispatch occurrence", model.ErrConflict); err != nil {
		return out, err
	}
	// All acceptance writes share this writer transaction. Recheck immediately
	// before its callback returns to WithTx's commit; receipt replay exits above.
	if err = leaser.checkEnqueueDeadline(ctx); err != nil {
		return out, err
	}
	if err = t.acceptDecisionClaim(ctx, b); err != nil {
		return out, err
	}
	return acceptanceResult(p, r), nil
}
func acceptanceResult(p hostproto.EnqueueParams, r daemonproto.DispatchLifecycleReceipt) hostproto.EnqueueResult {
	return hostproto.EnqueueResult{RunContractVersion: hostproto.RunContractVersion, AdmissionKey: p.LifecycleBinding.ProviderAdmissionKey, RunAdmission: *r.RunAdmission, Status: "accepted", DedupNamespaceID: p.ExpectedDedupNamespaceID, LifecycleReceipt: &r}
}
func checkPoolTaskAdmission(ctx context.Context, t *txStore, p hostproto.EnqueueParams, h dispatchHead, snapshot schedulerSnapshot) error {
	refuse := func(reason string) error {
		pe, err := daemonproto.EncodeDispatchAdmissionPolicyRefusal(daemonproto.DispatchAdmissionPolicyRefusal{ErrorKind: daemonproto.ErrorKindAdmissionPolicyRefused, Reason: reason, Binding: *p.LifecycleBinding, Generation: p.LifecycleHandle.Generation, ClaimID: p.LifecycleHandle.ClaimID, AcceptanceEffectID: p.AcceptanceEffectID, RequestDigest: p.RequestDigest})
		if err != nil {
			return err
		}
		return pe
	}
	task, err := t.GetTask(ctx, p.LifecycleBinding.TaskID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return refuse("task_missing")
		}
		return err
	}
	allowed := false
	for _, status := range workStateAllowlist {
		allowed = allowed || task.Status == status
	}
	for _, status := range blockedStateSkipList {
		allowed = allowed || task.Status == status
	}
	if !allowed {
		return refuse("task_state_unavailable")
	}
	reopened := false
	for _, r := range snapshot.Receipts {
		reopened = reopened || r.Kind == "reopen"
	}
	continuation, lookupErr := ReadContinuation(ctx, t, "", p.LifecycleBinding.RunID)
	if lookupErr != nil && !errors.Is(lookupErr, model.ErrNotFound) {
		return lookupErr
	}
	transferred := snapshot.schedulerTransfer != nil && snapshot.schedulerTransfer.Binding == *p.LifecycleBinding
	if task.LockedBy != "" {
		return refuse("task_hold_conflict")
	}
	switch {
	case continuation != nil:
		var req dispatch.EnqueueRequest
		if reopened || transferred || json.Unmarshal(p.Request, &req) != nil || continuation.Binding == nil || continuation.Binding.ProviderKey != p.LifecycleBinding.ProviderAdmissionKey || continuation.Plan.Source.TaskID != task.ID || continuation.Plan.Placement != "pool" || req.Run.PredecessorRunID != continuation.Authorization.Predecessor || task.ClaimedBy != hostproto.RedispatchClaimant || task.Status != model.TaskStatusInProgress || h.ownsTask || p.LifecycleBinding.EscalationID != "" {
			return refuse("task_hold_conflict")
		}
	case reopened:
		if !h.ownsTask || task.Status != model.TaskStatusInProgress || task.ClaimedBy != hostproto.RedispatchClaimant {
			return refuse("task_hold_conflict")
		}
	case h.ownsTask != transferred || task.ClaimedBy != "" || p.LifecycleBinding.EscalationID != "":
		return refuse("task_hold_conflict")
	}
	holds, err := competingDispatchTaskHolds(ctx, t.tx, task.ID, submissionAuthority(*p.LifecycleBinding, *p.LifecycleHandle, p.ExpectedDedupNamespaceID))
	if err != nil {
		return err
	}
	if holds != 0 {
		return refuse("task_hold_conflict")
	}
	return nil
}
