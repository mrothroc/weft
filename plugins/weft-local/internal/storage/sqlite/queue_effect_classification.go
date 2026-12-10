package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"reflect"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// verifyRetiredUnpublishedGrant accepts only the provider's original
// unpublished preparation and only while classification is still pending.
func (l *SQLiteTaskLeaser) verifyRetiredUnpublishedGrant(ctx context.Context, tx *sql.Tx, rec *QueueLeaseRecord, generation int64) (bool, error) {
	if generation == math.MaxInt64 {
		return false, nil
	}
	ref := rec.Run.Lease
	predicate, args := leaseExpiredPredicate(ref, generation+1, l.now())
	predicate += ` AND leased_by=? AND task_id=?
		AND json_extract(external_effect_recovery_grant,'$.QueueID')=id
		AND json_extract(external_effect_recovery_grant,'$.Generation')=?
		AND json_extract(external_effect_recovery_grant,'$.Expiry')=lease_expires_at
		AND external_effect_recovery_state='evidence_required'
		AND NOT EXISTS(SELECT 1 FROM worker_process_launches
			WHERE queue_id=task_queue.id AND lease_generation=json_extract(task_queue.external_effect_recovery_grant,'$.Generation'))`
	args = append(args, l.workerID, rec.TaskID, generation)
	rootFilter, rootArgs := leaseRootAdmission(l.queueRoot)
	if rootFilter != "" {
		predicate += " AND " + rootFilter
		args = append(args, rootArgs...)
	}
	predicate, args = appendRunAuthority(ctx, ref, predicate, args)
	result, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='pre_entry_verified',
		external_effect_recovery_reason=NULL WHERE `+predicate, args...)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func retiredEffectUnsettled(ctx context.Context, tx *sql.Tx, row string) (bool, error) {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_queue WHERE id=?
		AND external_effect_recovery_grant IS NOT NULL
		AND external_effect_recovery_state IN ('evidence_required','held'))`, row).Scan(&held)
	return held, err
}

// classifyRetiredEffect commits the locked decision or the gap recorded
// with retirement. The caller keeps the record lock for any record decision.
func (l *SQLiteTaskLeaser) classifyRetiredEffect(ctx context.Context, grant effectRetiredGrant, decision *string, slot *executor.ManagedEffectRecoverySlot) error {
	var preEntry *preEntryDecision
	err := l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		var gap sql.NullString
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT external_effect_recovery_reason,external_effect_recovery_grant FROM task_queue
			WHERE id=? AND ((status='leased' AND lease_generation-1=?) OR (status='pending' AND lease_generation>=?))
			AND COALESCE(lease_expires_at,'')=?
			AND external_effect_recovery_state='evidence_required'
			AND json_extract(external_effect_recovery_grant,'$.QueueID')=id
			AND json_extract(external_effect_recovery_grant,'$.Generation')=?
			AND json_extract(external_effect_recovery_grant,'$.RunID')=COALESCE(run_id,'')
			AND json_extract(external_effect_recovery_grant,'$.Attempt') IS run_attempt
			AND json_extract(external_effect_recovery_grant,'$.Expiry')=COALESCE(lease_expires_at,'')
			AND json_extract(external_effect_recovery_grant,'$.TaskID')=task_id
			AND json_extract(external_effect_recovery_grant,'$.Source')=project_root
			AND json_extract(external_effect_recovery_grant,'$.Owner')=COALESCE(leased_by,'')`, grant.QueueID, grant.Generation, grant.Generation, grant.Expiry, grant.Generation).Scan(&gap, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var original effectRetiredGrant
		if err := json.Unmarshal(raw, &original); err != nil {
			return err
		}
		if !reflect.DeepEqual(original, grant) {
			return nil
		}
		var reason string
		switch {
		case gap.Valid:
			reason, err = preferExactLaunchReason(ctx, tx, original, gap.String)
		case decision == nil:
			return nil
		case *decision != "":
			reason = *decision
		default:
			reason, err = exactLaunchCustody(ctx, tx, original)
		}
		if err != nil {
			return err
		}
		state := "held"
		if reason == "" {
			state = "pre_entry_verified"
		}
		result, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state=?,
			external_effect_recovery_reason=NULLIF(?,'') WHERE id=?`, state, reason, original.QueueID)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return errEffectClassificationChanged
		}
		if reason == "" {
			if slot != nil {
				preEntry = &preEntryDecision{grant: original, path: slot.WorktreePath(), raw: string(raw)}
				return preEntry.insert(ctx, tx)
			}
			return nil
		}
		return recordEffectHoldHistory(ctx, tx, original.TaskID, reason)
	})
	if err == nil && preEntry != nil {
		if proofErr := l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
			_, err := preEntry.consume(ctx, tx, slot)
			return err
		}); proofErr != nil {
			slog.WarnContext(ctx, "verified pre-entry discard proof could not be recorded")
		}
	}
	return err
}

func recordEffectHoldHistory(ctx context.Context, tx *sql.Tx, task, reason string) error {
	var status string
	err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", task).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // A queue-only payload has no task history.
	}
	if err != nil {
		return err
	}
	_, err = createStatusTransition(ctx, tx, model.CreateStatusTransition{
		TaskID: task, FromStatus: status, ToStatus: status,
		ChangedBy: "lease-recovery", Reason: "external-effect recovery: " + reason,
	})
	return err
}
