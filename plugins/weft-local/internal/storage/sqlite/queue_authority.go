package sqlite

import (
	"context"
	"errors"
	"math"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// leaseRootAdmission delegates to storage's shared Go/SQL root rule for
// acquisition, active authority and terminal receipts. It changes no other fence.
func leaseRootAdmission(root string) (string, []any) {
	return storage.LeaseRootAdmissionSQL(root)
}

// leaseLivenessPredicate is the single owner-independent active grant definition.
// An empty root is unscoped; callers must pass their authoritative root.
// Evaluate it inside the mutation transaction, never as read-before-write authority.
func leaseLivenessPredicate(ref executor.LeaseRef, generation int64, root string, now time.Time) (string, []any) {
	predicate, args := leaseIdentityPredicate(ref, generation)
	predicate += " AND external_effect_recovery_state<>'held' AND " + normalizedQueueExpiry("lease_expires_at") + " > ?"
	args = append(args, timefmt.Format(now.UTC()))
	rootFilter, rootArgs := leaseRootAdmission(root)
	if rootFilter != "" {
		predicate += " AND " + rootFilter
		args = append(args, rootArgs...)
	}
	return predicate + " AND " + poolTaskExclusiveSQL("task_queue.task_id"), args
}

// leaseAuthorityPredicate adds the registered owner to the shared liveness rule.
// Use it inside the mutation transaction, never as read-before-write authority.
func leaseAuthorityPredicate(ref executor.LeaseRef, generation int64, owner, root string, now time.Time) (string, []any) {
	predicate, args := leaseLivenessPredicate(ref, generation, root, now)
	return predicate + " AND leased_by=? AND " + admissionShapePredicate("") + " AND run_attempt>0", append(args, owner)
}

// boundLeaseAuthorityPredicate preserves the single liveness rule and compares
// supplied immutable run facts inside the same mutating statement.
func boundLeaseAuthorityPredicate(ctx context.Context, ref executor.LeaseRef, generation int64, owner, root string, now time.Time) (string, []any) {
	predicate, args := leaseAuthorityPredicate(ref, generation, owner, root, now)
	return appendRunAuthority(ctx, ref, predicate, args)
}
func appendRunAuthority(ctx context.Context, ref executor.LeaseRef, predicate string, args []any) (string, []any) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Run.Equal(executor.RunBinding{}) {
		return predicate, args
	}
	run := binding.Run
	if run.Validate() != nil || run.Lease != ref || run.Attempt > math.MaxInt64 {
		return predicate + " AND 0", args
	}
	version := 1
	if run.ProviderAdmissionKey != "" {
		version = 2
		predicate += " AND admission_key=?"
		args = append(args, run.ProviderAdmissionKey)
	}
	predicate += " AND COALESCE(grant_run_contract_version,1)=?"
	args = append(args, version)
	return predicate + " AND run_id=? AND run_attempt=? AND dispatched_at=? AND placement=? AND COALESCE(predecessor_run_id,'')=?", append(args, run.RunID, int64(run.Attempt), timefmt.Format(run.DispatchedAt), run.Placement, run.PredecessorRunID)
}

// poolTaskExclusiveSQL is repeated inside the grant UPDATE. A task guard is
// non-expiring; neither a host TTL nor a missing pool row retires it.
func poolTaskExclusiveSQL(column string) string {
	return "NOT EXISTS(SELECT 1 FROM adhoc_task_guards ag WHERE ag.task_id=" + column + ") AND NOT EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.task_id=" + column + " AND " + dispatchTaskHeldSQL("dh.") + ")"
}

// No pool history is borrowed as engine-drain proof. Reservation must also
// refuse an expired acquisition or a terminal history whose drain is unknown.
func adhocReservationPoolHoldsSQL() string {
	return `(SELECT count(*) FROM task_queue WHERE task_id=? AND (status='leased' OR COALESCE(run_attempt,0)>0))+(SELECT count(*) FROM task_completion_locks WHERE task_id=?)`
}

// SchedulerExecutionHeld reserves the local writer before inspecting competing
// execution authority. It must be called first in the recovery transaction;
// the reservation remains held through the subsequent typed task mutation.
func SchedulerExecutionHeld(ctx context.Context, store storage.Store, taskID string) (bool, error) {
	scoped, ok := store.(*txStore)
	if !ok {
		return false, errors.New("scheduler recovery requires a local writer transaction")
	}
	if _, err := scoped.tx.ExecContext(ctx, `UPDATE task_queue SET id=id WHERE 0`); err != nil {
		return false, err
	}
	var holds int
	err := scoped.tx.QueryRowContext(ctx, `SELECT (`+adhocReservationPoolHoldsSQL()+`)+
 (SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending' AND COALESCE(run_attempt,0)=0)+
 (SELECT count(*) FROM adhoc_task_guards WHERE task_id=?)+
 (SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=? AND `+dispatchTaskHeldSQL("")+`)+
 (SELECT count(*) FROM tasks WHERE id=? AND COALESCE(locked_by,'')<>'')`, taskID, taskID, taskID, taskID, taskID, taskID).Scan(&holds)
	return holds != 0, err
}

// leaseIdentityPredicate is the shared acquisition identity for live authority
// and expiry recovery. Neither caller may invent a second status/generation CAS.
func leaseIdentityPredicate(ref executor.LeaseRef, generation int64) (string, []any) {
	return "id=? AND status='leased' AND lease_generation=?", []any{ref.Token, generation}
}

// leaseExpiredPredicate fences expiry recovery of the same acquisition.
// Its caller validates the persisted run/root and competing holders under the
// reserved writer before applying this exact status/generation/expiry CAS.
func leaseExpiredPredicate(ref executor.LeaseRef, generation int64, now time.Time) (string, []any) {
	predicate, args := leaseIdentityPredicate(ref, generation)
	return predicate + " AND " + normalizedQueueExpiry("lease_expires_at") + " <= ?", append(args, timefmt.Format(now.UTC()))
}
