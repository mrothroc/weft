package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// The partial index contains only unsettled scheduler submissions. Exact
// journal lookups retain access to terminal evidence without visiting history.
const schedulerDispatchDiscoverySQL = `SELECT binding,scheduler_origin FROM dispatch_lifecycle_handles INDEXED BY dispatch_scheduler_due WHERE authority_kind='submission' AND provider_namespace=? AND json_extract(binding,'$.repo_root')=? AND scheduler_origin IS NOT NULL AND scheduler_settled=0 AND phase<>'rejected' AND run_id>? ORDER BY run_id LIMIT ?`
const schedulerDispatchExactSQL = `SELECT binding,scheduler_origin FROM dispatch_lifecycle_handles INDEXED BY dispatch_submission_run WHERE authority_kind='submission' AND provider_namespace=? AND run_id=? AND json_extract(binding,'$.repo_root')=? AND scheduler_origin IS NOT NULL AND run_id>? LIMIT ?`

// ReconcileSchedulerDispatch reads the transfer, acceptance and worker facts
// under the existing provider writer. It never derives an admission identity
// from a worker grant or from a host-local journal address.
func (s *SQLiteStore) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams, now func() time.Time, release storage.SchedulerDispatchRelease) (out daemonproto.SchedulerDispatchReconcileResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeSchedulerDispatchReconcileParams(raw); err != nil {
		return out, err
	}
	out = daemonproto.SchedulerDispatchReconcileResult{Version: 1, ProviderNamespace: p.ProviderNamespace, RepoRoot: p.RepoRoot, Observations: []daemonproto.SchedulerDispatchObservation{}, Complete: true}
	leaser := &SQLiteTaskLeaser{db: s.db, now: now}
	queueRoot := storage.CanonicalQueueRoot(p.RepoRoot)
	scope := `weft_queue_root_matches(q.project_root, ?) AND q.run_id IN (SELECT run_id FROM dispatch_lifecycle_handles
		INDEXED BY dispatch_scheduler_due WHERE authority_kind='submission' AND provider_namespace=?
		AND json_extract(binding,'$.repo_root')=? AND scheduler_origin IS NOT NULL
		AND scheduler_settled=0 AND phase<>'rejected' AND run_id>? ORDER BY run_id LIMIT ?)`
	args := []any{queueRoot, p.ProviderNamespace, p.RepoRoot, p.Cursor, p.Limit}
	if p.RunID != "" {
		scope = `weft_queue_root_matches(q.project_root, ?) AND q.run_id>? AND q.run_id=? AND EXISTS(
			SELECT 1 FROM dispatch_lifecycle_handles WHERE authority_kind='submission'
			AND run_id=q.run_id AND provider_namespace=? AND json_extract(binding,'$.repo_root')=?
			AND scheduler_origin IS NOT NULL)`
		args = []any{queueRoot, p.Cursor, p.RunID, p.ProviderNamespace, p.RepoRoot}
	}
	if err := leaser.retireSchedulerEffects(ctx, scope, args); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if e := dispatchReservationWriter(ctx, t.tx, p.ProviderNamespace); e != nil {
			return e
		}
		query := schedulerDispatchDiscoverySQL
		args := []any{p.ProviderNamespace, p.RepoRoot, p.Cursor, p.Limit + 1}
		if p.RunID != "" {
			query = schedulerDispatchExactSQL
			args = []any{p.ProviderNamespace, p.RunID, p.RepoRoot, p.Cursor, p.Limit + 1}
		}
		rows, e := t.tx.QueryContext(ctx, query, args...)
		if e != nil {
			return e
		}
		type entry struct{ binding, origin []byte }
		var entries []entry
		for rows.Next() {
			var v entry
			if e = rows.Scan(&v.binding, &v.origin); e != nil {
				_ = rows.Close()
				return e
			}
			entries = append(entries, v)
		}
		e = rows.Err()
		closeErr := rows.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		if len(entries) > p.Limit {
			entries = entries[:p.Limit]
			out.Complete = false
		}
		for _, v := range entries {
			transfer, e := daemonproto.DecodeSchedulerDispatchTransferReceipt(v.origin)
			if e != nil {
				return e
			}
			var b daemonproto.DispatchLifecycleBinding
			if e = json.Unmarshal(v.binding, &b); e != nil {
				return e
			}
			if b != transfer.Binding || transfer.Origin.ProviderNamespace != p.ProviderNamespace || b.RepoRoot != p.RepoRoot {
				return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			if e = t.RecoverSchedulerPoolRun(ctx, b.RunID, now, release); e != nil {
				return e
			}
			h, e := readDispatchHead(ctx, t.tx, b)
			if e != nil {
				return e
			}
			snapshot, e := t.dispatchSnapshot(ctx, h)
			if e != nil {
				return e
			}
			i := daemonproto.SchedulerDispatchExecutionIdentity{Version: 1, ProviderNamespace: p.ProviderNamespace, RepoRoot: p.RepoRoot, WorkKey: b.TaskID, AdmissionKey: b.AdmissionKey, ProviderAdmissionKey: b.ProviderAdmissionKey, Run: executor.RunAdmission{RunID: b.RunID, Placement: "pool"}, Origin: "scheduler", OccurrenceID: transfer.Origin.OccurrenceID, SelectionAcquisitionID: transfer.Source.AcquisitionID, SelectionGeneration: transfer.Source.Lease.Generation, State: "transferred"}
			for _, receipt := range snapshot.Receipts {
				if receipt.Kind == "acceptance" {
					i.Accepted = true
					i.Run = *receipt.RunAdmission
					i.State = "recovery"
				}
			}
			observation := daemonproto.SchedulerDispatchObservation{Identity: i, Transfer: transfer, Lifecycle: snapshot.DispatchLifecycleReadResult}
			if i.Accepted {
				var key, status, dispatched, placement string
				var predecessor, expiry, effectReason sql.NullString
				var retiredGeneration sql.NullInt64
				var effectState string
				var attempt, generation int64
				e = t.tx.QueryRowContext(ctx, `SELECT admission_key,status,dispatched_at,placement,predecessor_run_id,
					run_attempt,lease_generation,lease_expires_at,external_effect_recovery_state,
					external_effect_recovery_reason,`+effectOriginalGenerationSQL("external_effect_recovery_grant")+`
					FROM task_queue WHERE run_id=? AND task_id=? AND weft_queue_root_matches(project_root, ?)`, b.RunID, b.TaskID, queueRoot).Scan(
					&key, &status, &dispatched, &placement, &predecessor, &attempt, &generation, &expiry, &effectState, &effectReason, &retiredGeneration)
				if errors.Is(e, sql.ErrNoRows) {
					observation.RecoveryHold = "accepted_queue_missing"
				} else if e != nil {
					return e
				} else {
					// Compare the accepted row's opaque key. Never compute Kp here.
					if key != b.ProviderAdmissionKey || placement != i.Run.Placement || predecessor.String != i.Run.PredecessorRunID || dispatched != timefmt.Format(i.Run.DispatchedAt) {
						return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
					}
					switch status {
					case "pending":
						i.State = "pending"
					case "leased":
						i.State = "leased"
					case "completed", "failed":
						i.State = "recovery"
						observation.RecoveryHold = "terminal_feedback_missing"
					default:
						return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
					}
					if status == "leased" {
						if attempt <= 0 || generation <= 0 || !expiry.Valid {
							return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
						}
						if retiredGeneration.Valid {
							i.State = "recovery"
							i.WorkerGrant, e = schedulerWorkerGrant(attempt, retiredGeneration.Int64, "historical")
						} else {
							i.WorkerGrant, e = schedulerWorkerGrant(attempt, generation, "current")
						}
						if e != nil {
							return e
						}
						if effectState == "held" {
							observation.RecoveryHold = effectReason.String
						}
						due, e := timefmt.Parse(expiry.String)
						if e != nil {
							return e
						}
						due = due.UTC()
						// An indefinite process hold is no longer recoverable by a
						// lease-expiry timer. Re-advertising its past deadline
						// makes a single scheduler pass reconcile forever.
						// Keep the acquisition/capacity observation unchanged.
						var held bool
						if e = t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_process_holds WHERE run_id=? AND task_id=? AND registered_root=? AND retirement_generation=? AND capacity_state='held')`, b.RunID, b.TaskID, b.RepoRoot, generation).Scan(&held); e != nil {
							return e
						}
						if effectState != "held" && !held && (out.NextDue == nil || due.Before(*out.NextDue)) {
							out.NextDue = &due
						}
					}
				}
			}
			feedback, e := readSchedulerFeedback(ctx, t.tx, b)
			if e != nil {
				return e
			}
			if feedback != nil {
				if !i.Accepted {
					return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
				}
				observation.Outcome = feedback.Outcome
				observation.RecoveryHold = ""
				i.WorkerGrant = &feedback.WorkerGrant
				switch feedback.Outcome {
				case "complete":
					i.State = "complete"
				case "fail":
					i.State = "failed"
				case "escalate":
					i.State = "escalated"
				}
			}
			var cancelRaw []byte
			cancelErr := t.tx.QueryRowContext(ctx, "SELECT receipt FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND run_id=? AND effect_kind='scheduler_cancel'", b.RunID).Scan(&cancelRaw)
			if cancelErr == nil {
				receipt, e := daemonproto.DecodeSchedulerDispatchCancelResult(cancelRaw)
				if e != nil {
					return e
				}
				if receipt.Origin != transfer.Origin {
					return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
				}
				if receipt.Result == "applied" {
					if feedback != nil {
						return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
					}
					observation.Outcome = "cancel"
					observation.RecoveryHold = ""
					i.WorkerGrant = nil
					if i.Accepted {
						i.State = "cancelled"
					}
				}
			} else if !errors.Is(cancelErr, sql.ErrNoRows) {
				return cancelErr
			}
			observation.Identity = i
			out.Observations = append(out.Observations, observation)
		}
		if !out.Complete {
			out.Cursor = out.Observations[len(out.Observations)-1].Identity.Run.RunID
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	raw, err = json.Marshal(out)
	if err != nil {
		return out, err
	}
	return daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
}

func (s *SQLiteStore) SchedulerDispatchContract(ctx context.Context) (daemonproto.SchedulerDispatchContractResult, error) {
	ns, err := queueDedupNamespace(ctx, s.db)
	return daemonproto.SchedulerDispatchContractResult{Version: 1, Contract: daemonproto.SchedulerDispatchContract, ProviderNamespace: ns, LeaseVersion: 2, Methods: daemonproto.SchedulerDispatchMethods(), NegativeSeal: "durable-fenced-v1", Transfer: "atomic-selection-submission-v1", Feedback: "atomic-worker-outcome-v1", Cancellation: "exact-occurrence-v1", Retention: "authority-lifetime"}, err
}
