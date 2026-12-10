package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// effectRetiredGrant records the acquisition whose generation was retired.
// Null historical facts remain absent rather than being inferred from a worker
// registration or from the next acquisition.
type effectRetiredGrant struct {
	QueueID, TaskID, Source, RunID, Owner, Expiry string
	Generation                                    int64
	Attempt                                       *int64
	Host, WorkspaceKind, RuntimeLocator           *string
}

const unreadableEffectRetirement = "retirement_evidence_unreadable"

const leasedEffectRecoveryPredicate = "status='leased' AND external_effect_recovery_state='evidence_required' AND lease_expires_at IS NOT NULL"
const pendingEffectRecoveryPredicate = "status='pending' AND external_effect_recovery_state='evidence_required'"

var (
	errEffectRetirementChanged     = errors.New("expired grant changed during retirement")
	errEffectClassificationChanged = errors.New("retired grant changed during classification")
)

// Work with retained unreadable tuples without letting SQLite's JSON decoder
// abort queries for other acquisitions.
func effectOriginalGenerationSQL(column string) string {
	return `CASE WHEN json_valid(` + column + `) THEN CASE WHEN json_type(` + column + `,'$.Generation')='integer'
		THEN json_extract(` + column + `,'$.Generation') END END`
}

// retireExpiredEffectGrant commits the generation fence without classifying
// evidence. Callers that can prove pre-entry must own the record lock first
// and keep it through classification. A true result includes a matching
// retirement committed by a prior call.
func (l *SQLiteTaskLeaser) retireExpiredEffectGrant(ctx context.Context, ref executor.LeaseRef, observedExpiry string, gap string) (bool, error) {
	return l.retireEffectGrant(ctx, ref, observedExpiry, gap, nil)
}

func (l *SQLiteTaskLeaser) retireEffectGrant(ctx context.Context, ref executor.LeaseRef, observedExpiry, gap string, expected *effectRetiredGrant) (bool, error) {
	generation, err := parseLeaseGeneration(ref)
	if err != nil {
		return false, err
	}
	var retired bool
	err = l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		var err error
		retired, err = l.retireEffectGrantInTx(ctx, tx, ref, generation, observedExpiry, gap, expected)
		return err
	})
	return retired && err == nil, err
}

// The caller already owns the writer. This retires authority and preserves the
// original grant without inspecting or locking any workspace record.
func (l *SQLiteTaskLeaser) retireEffectGrantInTx(ctx context.Context, tx *sql.Tx, ref executor.LeaseRef, generation int64, observedExpiry, gap string, expected *effectRetiredGrant) (bool, error) {
	var grant effectRetiredGrant
	var saved, normalizedExpiry sql.NullString
	var status, state string
	grant.QueueID = ref.Token
	err := tx.QueryRowContext(ctx, `SELECT task_id, project_root, COALESCE(run_id,''),
		COALESCE(leased_by,''), COALESCE(lease_expires_at,''), lease_generation, run_attempt,
		process_host_json, external_effect_recovery_workspace_kind, external_effect_recovery_runtime_locator,
		external_effect_recovery_grant, status, external_effect_recovery_state,`+normalizedQueueExpiry("lease_expires_at")+`
		FROM task_queue WHERE id=?`, ref.Token).Scan(
		&grant.TaskID, &grant.Source, &grant.RunID, &grant.Owner, &grant.Expiry, &grant.Generation,
		&grant.Attempt, &grant.Host, &grant.WorkspaceKind, &grant.RuntimeLocator,
		&saved, &status, &state, &normalizedExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status != queueStatusLeased || state != "evidence_required" || grant.Expiry != observedExpiry {
		return false, nil
	}
	if saved.Valid {
		var original effectRetiredGrant
		if err := json.Unmarshal([]byte(saved.String), &original); err != nil {
			return false, err
		}
		retired := original.QueueID == ref.Token && original.Expiry == observedExpiry &&
			original.Generation == generation && grant.Generation-1 == generation &&
			(expected == nil || reflect.DeepEqual(original, *expected))
		if retired && gap != "" {
			_, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_reason=?
				WHERE id=? AND external_effect_recovery_reason IS NULL`, gap, ref.Token)
			return retired, err
		}
		return retired, nil
	}
	if grant.Generation != generation {
		return false, nil
	}
	// Recheck durable lookup facts under the writer before committing an
	// unreadable retirement. The filesystem is outside this transaction.
	if (expected != nil && !reflect.DeepEqual(grant, *expected)) || (expected == nil && gap != "" && grant.missingEvidence() != gap) {
		return false, nil
	}
	now := l.now().UTC()
	if !normalizedExpiry.Valid || timefmt.Format(now) < normalizedExpiry.String {
		return false, nil
	}
	if _, err := preserveUnknownGrantDebt(ctx, tx, ref.Token, now); err != nil {
		return false, err
	}
	encoded, err := json.Marshal(grant)
	if err != nil {
		return false, err
	}
	expired, args := leaseExpiredPredicate(ref, generation, now)
	disposition := "lease_generation=lease_generation+1"
	if generation == math.MaxInt64 {
		disposition = "external_effect_recovery_state='held'"
		gap = "generation_exhausted"
	}
	args = append([]any{string(encoded), gap}, args...)
	args = append(args, observedExpiry)
	result, err := tx.ExecContext(ctx, `UPDATE task_queue SET `+disposition+`,
		external_effect_recovery_grant=?, external_effect_recovery_reason=NULLIF(?,'')
		WHERE `+expired+` AND lease_expires_at=? AND external_effect_recovery_grant IS NULL`, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 1 {
		return false, errEffectRetirementChanged
	}
	if generation == math.MaxInt64 {
		return true, recordEffectHoldHistory(ctx, tx, grant.TaskID, gap)
	}
	return true, advanceOriginalProcessHoldFence(ctx, tx, grant)
}

func (g effectRetiredGrant) missingEvidence() string {
	if g.Host == nil || *g.Host == "" {
		return "runtime_origin_unverified"
	}
	if _, err := daemonproto.DecodeProcessHostIdentity([]byte(*g.Host)); err != nil {
		return "runtime_origin_unverified"
	}
	if g.RuntimeLocator == nil || *g.RuntimeLocator == "" {
		return "runtime_locator_missing"
	}
	return ""
}

// retireExpiredEffects handles grants that cannot yield record-based pre-entry
// proof. The original tuple remains the authority on restart.
func (l *SQLiteTaskLeaser) retireExpiredEffects(ctx context.Context, scope string, args []any) error {
	return l.sweepExpiredEffects(ctx, scope, args, false)
}

// Ordinary scheduler expiry samples its clock under the scheduler writer.
// Only effect reconciliation needs to sample before that transaction.
func (l *SQLiteTaskLeaser) retireSchedulerEffects(ctx context.Context, scope string, args []any) error {
	var needed bool
	probeArgs := append(append([]any(nil), args...), args...)
	err := l.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM task_queue q WHERE (`+leasedEffectRecoveryPredicate+` OR `+pendingEffectRecoveryPredicate+`) AND (`+scope+`)
		UNION ALL SELECT 1 FROM external_effect_pre_entry_decisions q INDEXED BY idx_effect_pre_entry_root WHERE `+scope+`) `,
		probeArgs...).Scan(&needed)
	if err != nil || !needed {
		return err
	}
	return l.retireExpiredEffects(ctx, scope, args)
}

func (l *SQLiteTaskLeaser) sweepExpiredEffects(ctx context.Context, scope string, args []any, allocating bool) error {
	now := l.now().UTC()
	exact := timefmt.Format(now)
	// Seek below the next UTC second using the original expiry index.
	// Include older spellings in the seek, then normalize for the exact cutoff.
	dueWhere := leasedEffectRecoveryPredicate + " AND lease_expires_at<? AND " +
		normalizedQueueExpiry("lease_expires_at") + "<=? AND (" + scope + ")"
	dueArgs := append([]any{timefmt.Format(now.Truncate(time.Second).Add(time.Second)), exact}, args...)
	probeArgs := append(append(append([]any(nil), dueArgs...), args...), args...)
	var leased, pending, proofs bool
	if err := l.db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM task_queue q INDEXED BY idx_task_queue_lease_expiry WHERE `+dueWhere+`),
		EXISTS(SELECT 1 FROM task_queue q INDEXED BY idx_task_queue_status WHERE `+pendingEffectRecoveryPredicate+` AND (`+scope+`)),
		EXISTS(SELECT 1 FROM external_effect_pre_entry_decisions q INDEXED BY idx_effect_pre_entry_root WHERE `+scope+`)`, probeArgs...).
		Scan(&leased, &pending, &proofs); err != nil {
		return err
	}
	if allocating && (leased || pending || proofs) {
		// Prefer unrelated runnable work over waiting on a record lock. An
		// empty poll still runs the bounded reconciliation needed for custody.
		if _, err := l.selectAdmission(ctx, l.db, now, "AND ("+scope+")", args); err == nil {
			ctx = executor.WithNonblockingEffectRecoveryLock(ctx)
		}
	}
	if proofs {
		if err := l.sweepPreEntryDecisions(ctx, scope, args); err != nil {
			return err
		}
	}
	if pending {
		if err := l.reconcilePendingEffects(ctx, scope, args); err != nil {
			return err
		}
	}
	if !leased {
		return nil
	}
	return l.reconcileDueEffectGrants(ctx, dueWhere, dueArgs)
}

func (l *SQLiteTaskLeaser) reconcileDueEffectGrants(ctx context.Context, dueWhere string, dueArgs []any) error {
	rows, err := l.db.QueryContext(ctx, `SELECT q.id,q.lease_generation,COALESCE(q.lease_expires_at,''),
		q.task_id,q.project_root,COALESCE(q.run_id,''),COALESCE(q.leased_by,''),q.run_attempt,
		q.process_host_json,q.external_effect_recovery_workspace_kind,q.external_effect_recovery_runtime_locator,
		q.external_effect_recovery_grant,q.external_effect_recovery_reason
		FROM task_queue q INDEXED BY idx_task_queue_lease_expiry WHERE `+dueWhere, dueArgs...)
	if err != nil {
		return err
	}
	var grants []effectSweepCandidate
	for rows.Next() {
		var grant effectRetiredGrant
		var saved, gap sql.NullString
		if err := rows.Scan(&grant.QueueID, &grant.Generation, &grant.Expiry, &grant.TaskID, &grant.Source,
			&grant.RunID, &grant.Owner, &grant.Attempt, &grant.Host, &grant.WorkspaceKind, &grant.RuntimeLocator,
			&saved, &gap); err != nil {
			return errors.Join(err, rows.Close())
		}
		grants = append(grants, effectSweepCandidate{grant, gap, saved})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, candidate := range grants {
		if err := l.reconcileEffectSweepCandidate(ctx, candidate); err != nil {
			return err
		}
	}
	return nil
}

type effectSweepCandidate struct {
	grant      effectRetiredGrant
	gap, saved sql.NullString
}

func (l *SQLiteTaskLeaser) reconcileEffectSweepCandidate(ctx context.Context, candidate effectSweepCandidate) error {
	unlock, err := l.tryEffectSweepLock(ctx, candidate.grant.QueueID)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	// A competing owner may have finished after this poll read its candidates.
	var generation int64
	var expiry string
	err = l.db.QueryRowContext(ctx, `SELECT lease_generation,COALESCE(lease_expires_at,'') FROM task_queue WHERE id=? AND `+
		leasedEffectRecoveryPredicate, candidate.grant.QueueID).Scan(&generation, &expiry)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || generation != candidate.grant.Generation || expiry != candidate.grant.Expiry {
		return err
	}
	grant := candidate.grant
	if candidate.saved.Valid {
		var original effectRetiredGrant
		if err := json.Unmarshal([]byte(candidate.saved.String), &original); err != nil || !matchesRetiredEffectGrant(grant, original) {
			return l.holdEffectReconciliationGap(ctx, grant, candidate.saved, unreadableEffectRetirement)
		}
		grant = original
	}
	err = l.reconcileExpiredEffect(ctx, grant, candidate.gap.String)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errEffectClassificationChanged):
		// Retirement has committed. Match the reserved generation and its
		// exact original tuple, whether it was saved this poll or earlier.
		if !candidate.saved.Valid {
			raw, err := json.Marshal(grant)
			if err != nil {
				return err
			}
			candidate.saved = sql.NullString{String: string(raw), Valid: true}
			candidate.grant.Generation++
		}
		err = l.holdEffectReconciliationGap(ctx, candidate.grant, candidate.saved, "classification_changed")
	case errors.Is(err, errEffectRetirementChanged):
		err = l.holdEffectReconciliationGap(ctx, candidate.grant, candidate.saved, "retirement_changed")
	}
	return err
}

func matchesRetiredEffectGrant(current, original effectRetiredGrant) bool {
	if current.Generation <= 1 {
		return false
	}
	current.Generation--
	return reflect.DeepEqual(current, original)
}

func (l *SQLiteTaskLeaser) holdEffectReconciliationGap(ctx context.Context, grant effectRetiredGrant, saved sql.NullString, reason string) error {
	raw := saved.String
	if !saved.Valid {
		encoded, err := json.Marshal(grant)
		if err != nil {
			return err
		}
		raw = string(encoded)
	}
	return l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		ref := executor.LeaseRef{Token: grant.QueueID, Generation: strconv.FormatInt(grant.Generation, 10)}
		now := l.now().UTC()
		expired, args := leaseExpiredPredicate(ref, grant.Generation, now)
		args = append([]any{reason, raw}, args...)
		args = append(args, grant.Expiry, grant.TaskID, grant.Source, grant.RunID, grant.Owner, grant.Attempt, saved)
		result, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='held',
			external_effect_recovery_reason=?, external_effect_recovery_grant=? WHERE `+expired+`
			AND external_effect_recovery_state='evidence_required' AND lease_expires_at=?
			AND task_id=? AND project_root=? AND COALESCE(run_id,'')=? AND COALESCE(leased_by,'')=?
			AND run_attempt IS ? AND external_effect_recovery_grant IS ?`, args...)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		if !saved.Valid {
			if _, err := preserveUnknownGrantDebt(ctx, tx, grant.QueueID, now); err != nil {
				return err
			}
		}
		return recordEffectHoldHistory(ctx, tx, grant.TaskID, reason)
	})
}

const effectRecoveryHostProbeBudget = 250 * time.Millisecond

func (l *SQLiteTaskLeaser) reconcileExpiredEffect(ctx context.Context, grant effectRetiredGrant, gap string) error {
	ref := executor.LeaseRef{Token: grant.QueueID, Generation: strconv.FormatInt(grant.Generation, 10)}
	if grant.Generation == math.MaxInt64 {
		_, err := l.retireEffectGrant(ctx, ref, grant.Expiry, "", &grant)
		return err
	}
	var slot *executor.ManagedEffectRecoverySlot
	if gap == "" {
		gap = grant.missingEvidence()
		if gap == "" {
			slot, gap = l.lockEffectRecoverySlot(ctx, grant, ref)
			if gap == executor.EffectRecoveryRecordBusy {
				return nil
			}
		}
	}
	if slot != nil {
		defer slot.Close()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	retired, err := l.retireEffectGrant(ctx, ref, grant.Expiry, gap, &grant)
	if err != nil || !retired {
		return err
	}
	var decision *string
	if slot != nil {
		reason := slot.AssessRetired()
		decision = &reason
	}
	return l.classifyRetiredEffect(ctx, grant, decision, slot)
}

func (l *SQLiteTaskLeaser) lockEffectRecoverySlot(ctx context.Context, grant effectRetiredGrant, ref executor.LeaseRef) (*executor.ManagedEffectRecoverySlot, string) {
	if reason := l.effectRecoveryOrigin(ctx, grant); reason != "" {
		return nil, reason
	}
	return grant.lockEffectRecoveryRecord(ctx, ref, "")
}

func (l *SQLiteTaskLeaser) effectRecoveryOrigin(ctx context.Context, grant effectRetiredGrant) string {
	if grant.Host == nil {
		return "runtime_origin_unverified"
	}
	origin, err := daemonproto.DecodeProcessHostIdentity([]byte(*grant.Host))
	if err != nil {
		return "runtime_origin_unverified"
	}
	probe := l.effectRecoveryHost
	if probe == nil {
		probe = procidentity.ProcessHostIdentity
	}
	hostProbe, cancel := context.WithTimeout(ctx, effectRecoveryHostProbeBudget)
	actual, err := probe(hostProbe)
	timedOut := errors.Is(hostProbe.Err(), context.DeadlineExceeded)
	cancel()
	if timedOut {
		return "runtime_origin_probe_timeout"
	}
	if err != nil || actual.ScopeID == "" || actual.DerivationVersion != origin.DerivationVersion {
		return "runtime_origin_unverified"
	}
	if actual.ScopeID != origin.ScopeID {
		return "runtime_origin_mismatch"
	}
	return ""
}

func (grant effectRetiredGrant) lockEffectRecoveryRecord(ctx context.Context, ref executor.LeaseRef, tree string) (*executor.ManagedEffectRecoverySlot, string) {
	if grant.RuntimeLocator == nil {
		return nil, "runtime_locator_missing"
	}
	if grant.Attempt == nil || *grant.Attempt <= 0 {
		return nil, "record_identity_conflict"
	}
	attempt, err := strconv.ParseUint(strconv.FormatInt(*grant.Attempt, 10), 10, 64)
	if err != nil {
		return nil, "record_identity_conflict"
	}
	key := executor.ManagedEffectRecoveryKey{Lease: ref, TaskID: grant.TaskID, RunID: grant.RunID, Attempt: attempt}
	if tree != "" {
		return executor.LockManagedPreEntryRecovery(ctx, *grant.RuntimeLocator, grant.Source, tree, key)
	}
	return executor.LockManagedEffectRecovery(ctx, *grant.RuntimeLocator, grant.Source, key)
}
