package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// PruneWorktree reserves the writer before looking up the exact token. Removal
// runs synchronously inside this bounded transaction; metadata remains for retry
// until the caller observes successful commit. Released inspects external holds,
// never grants queue authority. An empty registered root is always refused.
func PruneWorktree(ctx context.Context, store storage.Store, record executor.WorktreeRecord, root string, now time.Time, released func(context.Context) (bool, error), remove func(context.Context) error) (reason string, removed bool, err error) {
	if released == nil {
		return "invalid-callback", false, errors.New("worktree prune requires release and removal checks")
	}
	return pruneWorktree(ctx, store, record, root, now, func(ctx context.Context, _ *txStore) (storage.WorktreeDecisionRecovery, error) {
		resolved, err := released(ctx)
		return storage.WorktreeDecisionRecovery{InspectionReleased: resolved}, err
	}, worktreeRecoveryReferences, remove)
}

// PruneWorktreeWithDecisionRecovery is explicit inactive owner composition.
// Every decision/recovery read joins the existing writer, with no external
// release callback and no legacy outbox dependency.
func PruneWorktreeWithDecisionRecovery(ctx context.Context, store storage.Store, record executor.WorktreeRecord, root string, now time.Time, remove func(context.Context) error) (string, bool, error) {
	return pruneWorktree(ctx, store, record, root, now, func(ctx context.Context, tx *txStore) (storage.WorktreeDecisionRecovery, error) {
		return tx.InspectWorktreeDecisionRecovery(ctx, record)
	}, worktreeCheckpointReferences, remove)
}

func pruneWorktree(ctx context.Context, store storage.Store, record executor.WorktreeRecord, root string, now time.Time, inspect func(context.Context, *txStore) (storage.WorktreeDecisionRecovery, error), references func(context.Context, *sql.Tx, executor.WorktreeRecord) (bool, error), remove func(context.Context) error) (reason string, removed bool, err error) {
	if root == "" {
		return "empty-root", false, errors.New("worktree prune requires an authoritative source root")
	}
	if remove == nil {
		return "invalid-callback", false, errors.New("worktree prune requires release and removal checks")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ref, ok := record.LeaseReference()
	if record.ExternalEffectHeld() && (!ok || !record.EntryClosed || record.OwnerVerifiedPreEntry != nil || record.RecoveryCause != "" ||
		record.ExternalEffect == nil || record.ExternalEffect.Status != "unstarted") {
		return "external-effect-hold", false, nil
	}
	if !ok {
		return "legacy-record", false, nil
	}
	generation, err := strconv.ParseInt(ref.Generation, 10, 64)
	if err != nil || generation <= 0 {
		return "invalid-generation", false, nil
	}
	canonicalRoot, canonicalErr := executor.CanonicalWorktreePath(root)
	if canonicalErr != nil {
		return "source-conflict", false, canonicalErr
	}
	if record.SourceRoot != canonicalRoot {
		return "source-conflict", false, nil
	}
	if record.ExternalEffectHeld() {
		restored, err := restorePrunePreEntryDecision(ctx, store, record, ref, generation)
		if restored {
			// Removal compares the whole discovery snapshot under the lock.
			// Let the next pass discover the updated record.
			return "pre-entry-proof-restored", false, nil
		}
		return "external-effect-hold", false, err
	}
	err = ownTxOn(ctx, store, func(scoped storage.Store) error {
		tx, ok := scoped.(*txStore)
		if !ok {
			return errors.New("worktree prune requires SQLite transaction")
		}
		// Even an absent-row UPDATE obtains SQLite's writer reservation. No grant
		// column changes; every authority and recovery read occurs after this point.
		if _, err := tx.tx.ExecContext(ctx, `UPDATE task_queue SET id=id WHERE id=?`, ref.Token); err != nil {
			return err
		}
		if held, e := processTaskHeld(ctx, tx.tx, record.TaskID); e != nil {
			return e
		} else if held {
			reason = "process-drain-hold"
			return nil
		}
		var reservations int
		if err := tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_session_reservations WHERE task_id=? AND repo_root=? AND state IN ('reserved','bound')`, record.TaskID, root).Scan(&reservations); err != nil {
			return err
		}
		if reservations != 0 {
			reason = "dispatch-reservation"
			return nil
		}
		if executor.WorktreeRecordActivityStale(record.RootDir) {
			reason = "active-unknown"
			return nil
		}
		queueRoot := storage.CanonicalQueueRoot(root)
		predicate, args := leaseLivenessPredicate(ref, generation, queueRoot, now)
		var live int
		if err := tx.tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_queue WHERE "+predicate, args...).Scan(&live); err != nil {
			return err
		}
		if live != 0 {
			reason = "live-lease"
			return nil
		}
		var status, project, task, run, effectState string
		var expiry, originalGrant sql.NullString
		var rowGeneration int64
		rowErr := tx.tx.QueryRowContext(ctx, `SELECT status,project_root,task_id,`+normalizedQueueExpiry("lease_expires_at")+`,
			lease_generation,COALESCE(run_id,''),external_effect_recovery_state,external_effect_recovery_grant
			FROM task_queue WHERE id=?`, ref.Token).Scan(&status, &project, &task, &expiry, &rowGeneration, &run, &effectState, &originalGrant)
		absent := errors.Is(rowErr, sql.ErrNoRows)
		if rowErr != nil && !absent {
			return rowErr
		}
		if !absent && (!storage.LeaseRootAdmits(queueRoot, storage.QueueSessionRoot(queueRoot, project)) || task != record.TaskID) {
			reason = "queue-scope-conflict"
			return nil
		}
		if record.LastRenewalServerTime.IsZero() || record.LastRenewalServerTime.After(now) || record.HeartbeatInterval <= 0 || record.HeartbeatInterval > time.Duration(1<<62-1) {
			reason = "invalid-activity"
			return nil
		}
		terminal := status == queueStatusCompleted || status == queueStatusFailed
		verified := record.PreEntryDiscardVerified()
		verifiedPredecessor := verified && !absent && run == record.RunID && rowGeneration > generation
		verifiedPending := verified && status == queueStatusPending && run == record.RunID &&
			rowGeneration == generation && effectState == "pre_entry_verified"
		nextGrantAwaitingEvidence := verifiedPredecessor && effectState == "evidence_required" && !originalGrant.Valid
		if !absent && (effectState == "held" || (effectState == "evidence_required" && (!terminal || originalGrant.Valid))) &&
			!nextGrantAwaitingEvidence && matchesUnsettledEffectRecord(record, generation, rowGeneration, run, originalGrant) {
			reason = "external-effect-hold"
			return nil
		}
		expired := false
		if expiry.Valid {
			deadline, parseErr := timefmt.Parse(expiry.String)
			expired = parseErr == nil && !deadline.After(now)
		}
		orphan := absent || (expired && now.Sub(record.LastRenewalServerTime) > 2*record.HeartbeatInterval)
		inspection, proofErr := inspect(ctx, tx)
		if proofErr != nil {
			reason = "inspection-hold"
			return proofErr
		}
		if inspection.RecoveryHeld {
			reason = inspection.Reason
			return nil
		}
		positive := record.RecoveryDisposition == executor.WorktreeCleanupReady
		if record.RecoveryDisposition == executor.WorktreeInspectionOnly {
			positive = inspection.InspectionReleased || verified
		}
		unpublished := record.State == "allocating" && record.RecoveryDisposition == executor.WorktreeUnpublished
		differentGeneration := status == queueStatusLeased && rowGeneration > 0 && rowGeneration != generation
		deferred := (absent || terminal || verifiedPredecessor || verifiedPending) && positive
		unpublishedReleased := unpublished && (terminal || differentGeneration)
		if !orphan && !deferred && !unpublishedReleased {
			reason = "not-expired-and-idle"
			return nil
		}
		// An allocating record can also carry a refused-report recovery hold.
		// Its state alone cannot certify that recovery is finished.
		if !positive && !unpublished {
			reason = "recovery-unsettled"
			if record.State == "allocating" {
				reason = "ambiguous-allocation"
			}
			return nil
		}
		held, err := references(ctx, tx.tx, record)
		if err != nil {
			return err
		}
		if held {
			reason = "recovery-reference"
			return nil
		}
		if verified {
			if _, err := tx.tx.ExecContext(ctx, `DELETE FROM external_effect_pre_entry_decisions WHERE `+preEntryDecisionKey,
				record.RunID, ref.Token, generation); err != nil {
				return err
			}
		}
		if err := remove(ctx); err != nil {
			return fmt.Errorf("checked worktree removal: %w", err)
		}
		removed = true
		return nil
	})
	if err != nil {
		removed = false
		if reason == "" {
			reason = "prune-error"
		}
	}
	return reason, removed, err
}

// An unset original tuple on a held historical row proves no generation is
// safe to remove. Otherwise compare against the retired grant, not its fence.
func matchesUnsettledEffectRecord(record executor.WorktreeRecord, generation, rowGeneration int64, run string, saved sql.NullString) bool {
	if run != "" && record.RunID != "" && run != record.RunID {
		return false
	}
	if !saved.Valid {
		return generation == rowGeneration || run == "" || run == record.RunID
	}
	var original effectRetiredGrant
	if err := json.Unmarshal([]byte(saved.String), &original); err != nil {
		return true
	}
	if original.QueueID != record.LeaseToken || original.Generation <= 0 || original.TaskID != record.TaskID ||
		(original.RunID != "" && record.RunID != "" && original.RunID != record.RunID) {
		return true
	}
	return original.Generation == generation
}

func worktreeCheckpointReferences(ctx context.Context, tx *sql.Tx, record executor.WorktreeRecord) (bool, error) {
	want, err := executor.CanonicalWorktreePath(record.RootDir)
	if err != nil {
		return false, err
	}
	paths, err := tx.QueryContext(ctx, `SELECT task_id,workspace_path FROM gate_checkpoints`)
	if err != nil {
		return false, err
	}
	for paths.Next() {
		var task, path string
		if err := paths.Scan(&task, &path); err != nil {
			_ = paths.Close()
			return false, err
		}
		canonical, err := executor.CanonicalWorktreePath(path)
		if ((path == "" || err != nil) && task == record.TaskID) || (path != "" && err == nil && canonical == want) {
			_ = paths.Close()
			return true, nil
		}
	}
	if err := paths.Err(); err != nil {
		_ = paths.Close()
		return false, err
	}
	if err := paths.Close(); err != nil {
		return false, err
	}
	return false, nil
}

func worktreeRecoveryReferences(ctx context.Context, tx *sql.Tx, record executor.WorktreeRecord) (bool, error) {
	held, err := worktreeCheckpointReferences(ctx, tx, record)
	if err != nil || held {
		return held, err
	}
	want, err := executor.CanonicalWorktreePath(record.RootDir)
	if err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT task_id,event_json FROM pending_escalations WHERE consumed_at IS NULL`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var task string
		var raw []byte
		if err := rows.Scan(&task, &raw); err != nil {
			return false, err
		}
		var event executor.EscalationEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			if task == record.TaskID {
				return true, nil
			}
			continue
		}
		path := event.Metadata["worktree_path"]
		if path == "" {
			if task == record.TaskID {
				return true, nil
			}
			continue
		}
		canonical, err := executor.CanonicalWorktreePath(path)
		if (err != nil && task == record.TaskID) || (err == nil && canonical == want) {
			return true, nil
		}
	}
	return false, rows.Err()
}
