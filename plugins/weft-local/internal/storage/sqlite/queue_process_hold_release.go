package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"math"
	"strconv"
	"strings"
	"time"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// SettleInitialProcessLossProof accepts only the original loss operation under
// its existing native writer. It cannot upgrade a previously committed unknown
// hold. The audited operator decision will share this revision fence separately.
func (l *SQLiteTaskLeaser) SettleInitialProcessLossProof(ctx context.Context, store storage.Store, h storage.ProcessHold, proof public.ProcessDrain) (bool, error) {
	t, ok := store.(*txStore)
	if !ok {
		return false, errors.New("process proof requires native transaction")
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		return false, err
	}
	decoded, err := public.DecodeProcessDrain(raw)
	if err != nil || decoded.State != "proven_drained" {
		return false, storage.ErrProcessHoldConflict
	}
	if err = reserveLeaseWriter(ctx, t.tx); err != nil {
		return false, err
	}
	var existing int
	if err = t.tx.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_holds WHERE queue_id=? AND run_id=? AND run_attempt=? AND lease_generation=?", h.QueueID, h.RunID, h.Attempt, h.Lease.Generation).Scan(&existing); err != nil {
		return false, err
	}
	if existing != 0 {
		return false, storage.ErrProcessHoldConflict
	}
	h.Drain = public.ProcessDrain{State: "unknown", Evidence: decoded.Evidence, Reason: "initial_settlement"}
	retained, err := l.RetainProcessHold(ctx, store, h)
	if err != nil || !retained {
		return retained, err
	}
	var id string
	if err = t.tx.QueryRowContext(ctx, "SELECT hold_id FROM worker_process_holds WHERE queue_id=? AND run_id=? AND run_attempt=? AND lease_generation=?", h.QueueID, h.RunID, h.Attempt, h.Lease.Generation).Scan(&id); err != nil {
		return false, err
	}
	if err = compareAndSwapProcessHoldProof(ctx, t, id, 1, raw); err != nil {
		return false, err
	}
	generation, err := positiveProcessGeneration(h.Lease.Generation)
	if err != nil {
		return false, err
	}
	predicate, args := leaseIdentityPredicate(executor.LeaseRef{Token: h.QueueID, Generation: h.Lease.Generation}, generation)
	args = append([]any{formatTime(l.mutationNow(ctx))}, args...)
	result, err := t.tx.ExecContext(ctx, "UPDATE task_queue SET lease_expires_at=? WHERE "+predicate, args...)
	if err != nil {
		return false, err
	}
	if err = requireRowsAffected(result, "expire positively drained loss", storage.ErrProcessHoldFence); err != nil {
		return false, err
	}
	return false, nil
}

// This is a synchronous proof decision under the original report authority,
// never an expiry/reaper/timer inference. Both decisions use a hold revision CAS.
func compareAndSwapProcessHoldProof(ctx context.Context, t *txStore, id string, revision uint64, proof json.RawMessage, recovered ...time.Time) error {
	var recoveredAt any
	if len(recovered) == 1 {
		recoveredAt = formatTime(recovered[0])
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE worker_process_holds SET recovered_at=?,capacity_state='proven_drained',material_state='proven_drained',hold_revision=hold_revision+1,retirement_proof_json=? WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`, recoveredAt, string(proof), id, revision)
	if err != nil {
		return err
	}
	return requireRowsAffected(result, "commit process drain proof", storage.ErrProcessHoldConflict)
}

// processHoldOperatorKey is private, transaction-local authority to retire only
// the matching original lock while retaining unproven material custody.
type processHoldOperatorKey struct{}

func processHoldReleaseLockAuthorized(ctx context.Context, q queueSQL, want CompletionLock) bool {
	id, ok := ctx.Value(processHoldOperatorKey{}).(string)
	if !ok {
		return false
	}
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM worker_process_holds WHERE hold_id=? AND task_id=? AND queue_id=? AND lease_generation=? AND registered_root=? AND capacity_state='held'`, id, want.TaskID, want.QueueID, want.Generation, want.Root).Scan(&n)
	return err == nil && n == 1
}

// ReleaseProcessHold is the sole explicit operator capacity override. Its caller
// owns commit; every audit, claim, lock and eligibility effect rolls back together.
func (t *txStore) ReleaseProcessHold(ctx context.Context, p public.WorkerReleaseHoldParams, actor string, now func() time.Time, release storage.SchedulerDispatchRelease) (public.WorkerReleaseHoldResult, error) {
	var zero public.WorkerReleaseHoldResult
	raw, err := json.Marshal(p)
	if err != nil {
		return zero, err
	}
	if _, err = public.DecodeWorkerReleaseHoldParams(raw); err != nil {
		return zero, storage.ErrProcessHoldConflict
	}
	if !strings.HasPrefix(actor, "uid:") {
		return zero, storage.ErrProcessHoldConflict
	}
	uid, e := strconv.ParseUint(strings.TrimPrefix(actor, "uid:"), 10, 64)
	if e != nil || actor != "uid:"+strconv.FormatUint(uid, 10) || now == nil {
		return zero, storage.ErrProcessHoldConflict
	}
	if err = reserveLeaseWriter(ctx, t.tx); err != nil {
		return zero, err
	}
	var recoveryID int
	if err = t.tx.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_recovery_operations WHERE operation_id=?", p.OperationID).Scan(&recoveryID); err != nil {
		return zero, err
	}
	if recoveryID != 0 {
		return zero, storage.ErrProcessHoldConflict
	}
	intentRaw, _ := json.Marshal(struct {
		Params public.WorkerReleaseHoldParams
		Actor  string
	}{p, actor})
	sum := sha256.Sum256(intentRaw)
	intent := hex.EncodeToString(sum[:])
	var priorID, priorIntent string
	err = t.tx.QueryRowContext(ctx, "SELECT hold_id,release_intent_digest FROM worker_process_holds WHERE release_operation_id=?", p.OperationID).Scan(&priorID, &priorIntent)
	if err == nil {
		if priorID != p.HoldID || priorIntent != intent {
			return zero, storage.ErrProcessHoldConflict
		}
		h, e := getProcessHold(ctx, t.tx, priorID)
		if e != nil {
			return zero, e
		}
		if h.Release == nil {
			return zero, storage.ErrProcessHoldConflict
		}
		r := *h.Release
		r.Replayed = true
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	h, err := getProcessHold(ctx, t.tx, p.HoldID)
	if errors.Is(err, storage.ErrProcessHoldNotFound) {
		return zero, storage.ErrProcessHoldConflict
	}
	if err != nil {
		return zero, err
	}
	if h.Provider != "weft-local" || h.Revision != p.ExpectedHoldRevision || h.CapacityState != "held" {
		return zero, storage.ErrProcessHoldConflict
	}
	g, err := readProcessHoldGrant(ctx, t.tx, h.QueueID)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, storage.ErrProcessHoldConflict
	}
	if err != nil {
		return zero, err
	}
	generation, err := positiveProcessGeneration(h.RetirementGeneration)
	if err != nil {
		return zero, err
	}
	queueRoot := storage.CanonicalQueueRoot(h.Root)
	if g.task != h.TaskID || g.run != h.RunID || g.attempt != h.Attempt || g.worker != h.WorkerID || !storage.LeaseRootAdmits(queueRoot, storage.QueueSessionRoot(queueRoot, g.root)) || g.generation != generation || !g.required {
		return zero, storage.ErrProcessHoldConflict
	}
	at := now().UTC()
	if at.IsZero() {
		return zero, errors.New("release clock unavailable")
	}
	snapshot := public.WorkerHoldReleaseSnapshot{CapturedAt: at.UTC(), RetainedObservedAt: h.ObservedAt, ProcessDrain: h.Drain, FreshCensusState: "unavailable", UnavailableReason: "no_authenticated_engine_host_observer"}
	digest, err := public.WorkerHoldReleaseSnapshotDigest(snapshot)
	if err != nil {
		return zero, err
	}
	auditID := uuid.NewString()
	effect, err := t.processHoldReleaseEligibility(ctx, *h, g, release, auditID)
	if err != nil {
		return zero, err
	}
	if err = t.fenceResolvedProcessGrant(ctx, *h, g, effect, at); err != nil {
		return zero, err
	}

	audit := public.WorkerHoldReleaseAudit{AuditID: auditID, OperationID: p.OperationID, Provider: h.Provider, WorkerID: h.WorkerID, HoldID: h.ID, ExpectedHoldRevision: p.ExpectedHoldRevision, ResultingHoldRevision: p.ExpectedHoldRevision + 1, Actor: actor, ActorSource: "local_os_project_owner", Reason: p.Reason, RecordedAt: at.UTC(), TaskID: h.TaskID, RunID: h.RunID, ExecutionID: h.ExecutionID, LeaseID: coreworker.LeaseID(h.Lease), Disposition: "operator_released_unproven", QueueEffect: effect, Snapshot: snapshot, SnapshotDigest: digest}
	r := public.WorkerReleaseHoldResult{Audit: audit}
	receipt, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	if _, err = public.DecodeWorkerReleaseHoldResult(receipt); err != nil {
		return zero, err
	}
	snapshotRaw, err := json.Marshal(snapshot)
	if err != nil {
		return zero, err
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE worker_process_holds SET pending_census_id=NULL,pending_census_principal=NULL,capacity_state='operator_released_unproven',hold_revision=hold_revision+1,release_operation_id=?,release_intent_digest=?,release_audit_id=?,release_actor=?,release_actor_source=?,release_reason=?,released_at=?,release_snapshot_json=?,release_snapshot_digest=?,release_queue_effect=?,release_receipt_json=? WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`, p.OperationID, intent, auditID, actor, audit.ActorSource, p.Reason, formatTime(at.UTC()), string(snapshotRaw), digest, effect, string(receipt), h.ID, p.ExpectedHoldRevision)
	if err != nil {
		return zero, err
	}
	if err = requireRowsAffected(result, "audit explicit process hold release", storage.ErrProcessHoldConflict); err != nil {
		return zero, err
	}
	return r, nil
}

func (t *txStore) processHoldReleaseEligibility(ctx context.Context, h storage.ProcessHold, g processHoldGrant, release storage.SchedulerDispatchRelease, auditID string) (string, error) {
	var others int
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM worker_process_holds WHERE task_id=? AND hold_id<>? AND capacity_state='held'`, h.TaskID, h.ID).Scan(&others); err != nil {
		return "", err
	}
	if others != 0 {
		return "still_held", nil
	}
	if g.status != "leased" && g.status != "pending" {
		return "not_runnable", nil
	}
	effectHeld, err := retiredEffectUnsettled(ctx, t.tx, h.QueueID)
	if err != nil {
		return "", err
	}
	if effectHeld {
		return "still_held", nil
	}
	task, err := t.GetTask(ctx, h.TaskID)
	if errors.Is(err, model.ErrNotFound) {
		return "not_runnable", nil
	}
	if err != nil {
		return "", err
	}
	work := false
	for _, status := range workStateAllowlist {
		work = work || task.Status == status
	}
	if !work {
		return "not_runnable", nil
	}
	var exclusive int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE id=? AND `+poolTaskExclusiveSQL("task_queue.task_id"), h.QueueID).Scan(&exclusive); err != nil {
		return "", err
	}
	if exclusive != 1 {
		return "", storage.ErrProcessHoldConflict
	}
	operatorCtx := context.WithValue(ctx, processHoldOperatorKey{}, h.ID)
	metadata := map[string]string{"process_hold_release_audit_id": auditID}
	if operation, ok := ctx.Value(processHoldCensusKey{}).(string); ok {
		metadata = map[string]string{"process_hold_recovery_operation_id": operation}
	}
	custody := originalGrantCustody{TaskID: h.TaskID, Root: h.Root, QueueID: h.QueueID, Generation: h.Lease.Generation, Worker: g.worker, RunID: h.RunID, SessionID: h.SessionID}
	if err := t.releaseOriginalGrantCustody(ctx, operatorCtx, task, custody, release, metadata, storage.ErrProcessHoldConflict); err != nil {
		return "", err
	}
	advance, guard, args := leaseGenerationAdvance("lease_generation", math.MaxInt64)
	// Original owner/root/run were read and matched under the reserved writer.
	// The UPDATE repeats the immutable acquisition fence without reimplementing
	// active lease liveness/owner authority (this is an explicit retirement).
	values := append([]any{h.QueueID, g.generation, h.RunID, h.Attempt, g.root}, args...)
	result, err := t.tx.ExecContext(ctx, `UPDATE task_queue SET status='pending',lease_expires_at=NULL,`+advance+` WHERE id=? AND lease_generation=? AND run_id=? AND run_attempt=? AND project_root=? AND status IN ('leased','pending') AND `+guard, values...)
	if err != nil {
		return "", err
	}
	if err = requireRowsAffected(result, "make retained row eligible", storage.ErrProcessHoldConflict); err != nil {
		return "", err
	}
	return "requeued", nil
}
