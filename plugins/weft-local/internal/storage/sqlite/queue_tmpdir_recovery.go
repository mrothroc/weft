package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// HoldWorkspaceRecovery retires the live tmpdir grant while retaining its row
// and original acquisition for recovery. A lost acknowledgment can be retried.
func (l *SQLiteTaskLeaser) HoldWorkspaceRecovery(ctx context.Context, ref executor.LeaseRef, reason, locator string) error {
	generation, err := parseLeaseGeneration(ref)
	if err != nil {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, err)
	}
	if !daemonproto.ValidWorkspaceRecoveryReason(reason) || !daemonproto.ValidWorkspaceRecoveryPath(locator) {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, errors.New("invalid workspace recovery hold"))
	}
	err = l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		return l.holdWorkspaceRecoveryInTx(ctx, tx, ref, generation, reason, locator)
	})
	if err != nil {
		return err
	}
	l.mu.Lock()
	if l.activeRows[ref.Token] == ref.Generation {
		delete(l.activeRows, ref.Token)
	}
	l.mu.Unlock()
	return nil
}

func (l *SQLiteTaskLeaser) holdWorkspaceRecoveryInTx(ctx context.Context, tx *sql.Tx, ref executor.LeaseRef, generation int64, reason, locator string) error {
	now := l.now().UTC()
	predicate, args := boundLeaseAuthorityPredicate(ctx, ref, generation, l.workerID, l.queueRoot, now)
	holdable, holdableArgs := tmpdirHoldablePredicate()
	predicate += " AND " + holdable
	args = append(args, holdableArgs...)
	grant := effectRetiredGrant{QueueID: ref.Token}
	var saved, savedReason, recorded sql.NullString
	var status, state string
	var eligible bool
	err := tx.QueryRowContext(ctx, `SELECT task_id, project_root, COALESCE(run_id,''),
		COALESCE(leased_by,''), COALESCE(lease_expires_at,''), lease_generation, run_attempt,
		process_host_json, external_effect_recovery_workspace_kind, external_effect_recovery_runtime_locator,
		external_effect_recovery_grant, status, external_effect_recovery_state, external_effect_recovery_reason,
		CASE WHEN `+predicate+` THEN 1 ELSE 0 END FROM task_queue WHERE id=?`, append(args, ref.Token)...).Scan(
		&grant.TaskID, &grant.Source, &grant.RunID, &grant.Owner, &grant.Expiry, &grant.Generation,
		&grant.Attempt, &grant.Host, &grant.WorkspaceKind, &recorded, &saved, &status, &state, &savedReason, &eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossNotFound, nil)
	}
	if err != nil {
		return err
	}
	if state == "held" && status == queueStatusLeased && grant.Owner == l.workerID &&
		grant.WorkspaceKind != nil && *grant.WorkspaceKind == daemonproto.ExternalEffectWorkspaceTmpdir &&
		grant.Generation-1 == generation && saved.Valid && savedReason.String == reason {
		var original effectRetiredGrant
		if err := json.Unmarshal([]byte(saved.String), &original); err != nil {
			return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, err)
		}
		if original.QueueID == ref.Token && original.Generation == generation {
			return nil
		}
	}
	if !eligible {
		return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, nil)
	}
	// The allocation recorded at acquisition is authoritative: a report that
	// names another path is still held, under the recorded allocation.
	grant.RuntimeLocator = &locator
	if recorded.Valid && recorded.String != locator {
		l.logger.WarnContext(ctx, "tmpdir recovery hold names another allocation than acquisition recorded; holding the recorded one",
			"reason", "tmpdir_allocation_locator_mismatch", "task_id", grant.TaskID, "lease_generation", ref.Generation, "reported", locator, "recorded", recorded.String)
		grant.RuntimeLocator = &recorded.String
	}
	return writeTmpdirRecoveryHold(ctx, tx, now, grant, reason, predicate, args,
		l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalRefused, nil))
}

// tmpdirHoldablePredicate selects a tmpdir grant still under its original
// acquisition. The generation guard keeps the advance below overflow.
func tmpdirHoldablePredicate() (string, []any) {
	_, guard, args := leaseGenerationAdvance("lease_generation", math.MaxInt64)
	return "external_effect_recovery_state='out_of_scope' AND external_effect_recovery_workspace_kind='tmpdir' AND " + guard, args
}

// writeTmpdirRecoveryHold is the one write of the retained tmpdir held shape,
// shared by the live worker's report and the coordinator's expiry hold. The
// caller's predicate must include tmpdirHoldablePredicate.
func writeTmpdirRecoveryHold(ctx context.Context, tx *sql.Tx, now time.Time, grant effectRetiredGrant, reason, predicate string, args []any, refused error) error {
	encoded, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	// Preserve process-capacity debt under the original generation before
	// fencing it. Its audited release must still reach this held queue row.
	if _, err := preserveUnknownGrantDebt(ctx, tx, grant.QueueID, now); err != nil {
		return err
	}
	advance, _, _ := leaseGenerationAdvance("lease_generation", math.MaxInt64)
	result, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='held',
		external_effect_recovery_reason=?, external_effect_recovery_grant=?, `+advance+` WHERE `+predicate,
		append([]any{reason, string(encoded)}, args...)...)
	if err != nil {
		return err
	}
	if err := requireRowsAffected(result, "hold retained tmpdir grant", refused); err != nil {
		return err
	}
	if err := advanceOriginalProcessHoldFence(ctx, tx, grant); err != nil {
		return err
	}
	return recordEffectHoldHistory(ctx, tx, grant.TaskID, reason)
}

// tmpdirUncoveredChangesReason is the reason the worker's live hold reports
// for a retained tmpdir run (core/worker holdRunWorkspaceRecovery).
const tmpdirUncoveredChangesReason = "tmpdir_uncovered_changes"

// expiredTmpdirGrantPredicate selects a tmpdir grant that expired while still
// leased: no terminal report, release or hold ever left the original grant.
func expiredTmpdirGrantPredicate(now time.Time) (string, []any) {
	holdable, args := tmpdirHoldablePredicate()
	return "status='leased' AND external_effect_recovery_grant IS NULL AND lease_expires_at IS NOT NULL AND " +
		normalizedQueueExpiry("lease_expires_at") + "<=? AND " + holdable, append([]any{timefmt.Format(now)}, args...)
}

// notSchedulerLinked leaves a scheduler-linked run to its recovery owner,
// RecoverSchedulerPoolRun, which admission requires before any allocation and
// which holds an expired tmpdir run through holdExpiredTmpdirRunInTx.
const notSchedulerLinked = " AND NOT EXISTS(SELECT 1 FROM dispatch_lifecycle_receipts r WHERE r.run_id=task_queue.run_id AND r.effect_kind='scheduler_transfer')"

// holdExpiredTmpdirGrants commits the coordinator-side hold for every expired
// tmpdir grant in scope before any admission or reap can reach it. A worker
// that dies mid-run reports nothing, so its retained allocation is held under
// the path recorded at acquisition. The hold is committed on its own so an
// empty poll never rolls it back.
func (l *SQLiteTaskLeaser) holdExpiredTmpdirGrants(ctx context.Context, rootFilter string, rootArgs []any) error {
	due, dueArgs := expiredTmpdirGrantPredicate(l.now().UTC())
	var candidate int
	err := l.db.QueryRowContext(ctx, `SELECT 1 FROM task_queue WHERE `+due+notSchedulerLinked+` `+rootFilter+` LIMIT 1`, append(dueArgs, rootArgs...)...).Scan(&candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var held []executor.LeaseRef
	err = l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		var err error
		held, err = l.holdExpiredTmpdirGrantsInTx(ctx, tx, l.now().UTC(), rootFilter, rootArgs)
		return err
	})
	if err != nil {
		return err
	}
	l.mu.Lock()
	for _, ref := range held {
		if l.activeRows[ref.Token] == ref.Generation {
			delete(l.activeRows, ref.Token)
		}
	}
	l.mu.Unlock()
	return nil
}

// holdExpiredTmpdirGrantsInTx holds each expired tmpdir grant in scope inside
// the caller's writer transaction and returns the original grants it retired.
func (l *SQLiteTaskLeaser) holdExpiredTmpdirGrantsInTx(ctx context.Context, tx *sql.Tx, now time.Time, rootFilter string, rootArgs []any) ([]executor.LeaseRef, error) {
	due, dueArgs := expiredTmpdirGrantPredicate(now)
	grants, err := readExpiredTmpdirGrants(ctx, tx, due+notSchedulerLinked+" "+rootFilter, append(dueArgs, rootArgs...))
	if err != nil {
		return nil, err
	}
	held := make([]executor.LeaseRef, 0, len(grants))
	for _, grant := range grants {
		if err := holdExpiredTmpdirGrant(ctx, tx, now, grant, l.logger); err != nil {
			return nil, err
		}
		held = append(held, executor.LeaseRef{Token: grant.QueueID, Generation: strconv.FormatInt(grant.Generation, 10)})
	}
	return held, nil
}

// holdExpiredTmpdirRunInTx is the scheduler recovery owner's tmpdir arm: an
// expired scheduler-linked tmpdir run is held exactly like any other expired
// tmpdir run instead of returning to pending. It reports whether it held.
func holdExpiredTmpdirRunInTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error) {
	due, dueArgs := expiredTmpdirGrantPredicate(now)
	grants, err := readExpiredTmpdirGrants(ctx, tx, due+" AND id=?", append(dueArgs, id))
	if err != nil || len(grants) == 0 {
		return false, err
	}
	return true, holdExpiredTmpdirGrant(ctx, tx, now, grants[0], slog.Default())
}

func readExpiredTmpdirGrants(ctx context.Context, tx *sql.Tx, where string, args []any) ([]effectRetiredGrant, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, task_id, project_root, COALESCE(run_id,''), COALESCE(leased_by,''),
		COALESCE(lease_expires_at,''), lease_generation, run_attempt, process_host_json,
		external_effect_recovery_workspace_kind, external_effect_recovery_runtime_locator
		FROM task_queue WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	var grants []effectRetiredGrant
	for rows.Next() {
		var grant effectRetiredGrant
		var recorded sql.NullString
		if err = rows.Scan(&grant.QueueID, &grant.TaskID, &grant.Source, &grant.RunID, &grant.Owner, &grant.Expiry,
			&grant.Generation, &grant.Attempt, &grant.Host, &grant.WorkspaceKind, &recorded); err != nil {
			_ = rows.Close()
			return nil, err
		}
		// A row acquired before allocations were recorded has no locator.
		// It is held anyway: blocking re-acquisition outranks discardability.
		if recorded.Valid && daemonproto.ValidWorkspaceRecoveryPath(recorded.String) {
			grant.RuntimeLocator = &recorded.String
		}
		grants = append(grants, grant)
	}
	return grants, errors.Join(rows.Err(), rows.Close())
}

// holdExpiredTmpdirGrant fences the exact expired acquisition and writes the
// shared held shape.
func holdExpiredTmpdirGrant(ctx context.Context, tx *sql.Tx, now time.Time, grant effectRetiredGrant, logger *slog.Logger) error {
	due, dueArgs := expiredTmpdirGrantPredicate(now)
	predicate, args := leaseExpiredPredicate(executor.LeaseRef{Token: grant.QueueID}, grant.Generation, now)
	predicate += " AND COALESCE(leased_by,'')=? AND " + due
	args = append(append(args, grant.Owner), dueArgs...)
	if err := writeTmpdirRecoveryHold(ctx, tx, now, grant, tmpdirUncoveredChangesReason, predicate, args, errEffectRetirementChanged); err != nil {
		return err
	}
	logger.WarnContext(ctx, "held an expired tmpdir run that reported no outcome; its allocation is retained for the operator",
		"reason", "tmpdir_grant_expired_unreported", "task_id", grant.TaskID, "lease_generation", grant.Generation, "owner", grant.Owner)
	return nil
}

// recordTmpdirAllocation records the allocation a tmpdir grant's worker will
// create, so the coordinator can name it even if the worker never reports.
// An unusable registered root refuses the acquisition.
func recordTmpdirAllocation(ctx context.Context, tx *sql.Tx, root, id string, generation int64) error {
	allocation, err := executor.TmpdirAllocationPath(root, executor.LeaseRef{Token: id, Generation: strconv.FormatInt(generation, 10)})
	if err != nil {
		return fmt.Errorf("tmpdir worker registered no usable private allocation root: %w", err)
	}
	if !daemonproto.ValidWorkspaceRecoveryPath(allocation) {
		return fmt.Errorf("tmpdir allocation %q is not a valid recovery path", allocation)
	}
	predicate, args := leaseIdentityPredicate(executor.LeaseRef{Token: id}, generation)
	result, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_runtime_locator=? WHERE `+predicate, append([]any{allocation}, args...)...)
	if err != nil {
		return err
	}
	return requireRowsAffected(result, "record tmpdir allocation", errors.New("tmpdir grant changed before its allocation was recorded"))
}
