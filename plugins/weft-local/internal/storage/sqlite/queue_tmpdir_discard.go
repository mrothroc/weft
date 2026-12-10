package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// heldTmpdirRow is one held queue row with its retained original grant.
type heldTmpdirRow struct {
	id, task, run, root, status, owner, kind, reason, saved string
	generation                                              int64
	grant                                                   effectRetiredGrant
}

// DiscardTmpdirRecoveryHold is the sole audited operator transition out of a
// held built-in tmpdir recovery row. It marks the row failed and frees the
// original acquisition's task custody; it never deletes the allocation and
// never makes the row admissible again.
func (t *txStore) DiscardTmpdirRecoveryHold(ctx context.Context, p public.WorkspaceRecoveryDiscardHeldParams, actor string, now func() time.Time, release storage.SchedulerDispatchRelease) (public.WorkspaceRecoveryDiscardHeldResult, error) {
	var zero public.WorkspaceRecoveryDiscardHeldResult
	raw, err := json.Marshal(p)
	if err != nil {
		return zero, err
	}
	if _, err = public.DecodeWorkspaceRecoveryDiscardHeldParams(raw); err != nil || !operator.ValidPrincipal(actor) {
		return zero, storage.ErrTmpdirRecoveryConflict
	}
	if now == nil {
		return zero, errors.New("discard clock unavailable")
	}
	if err = reserveLeaseWriter(ctx, t.tx); err != nil {
		return zero, err
	}
	intentRaw, err := json.Marshal(struct {
		Params public.WorkspaceRecoveryDiscardHeldParams
		Actor  string
	}{p, actor})
	if err != nil {
		return zero, err
	}
	sum := sha256.Sum256(intentRaw)
	intent := hex.EncodeToString(sum[:])
	if r, replayed, err := t.replayTmpdirRecoveryDiscard(ctx, p.OperationID, intent); replayed || err != nil {
		return r, err
	}
	row, err := t.findHeldTmpdirRow(ctx, p)
	if err != nil {
		return zero, err
	}
	var held int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM worker_process_holds WHERE queue_id=? AND capacity_state='held'`, row.id).Scan(&held); err != nil {
		return zero, err
	}
	if held != 0 {
		return zero, storage.ErrTmpdirRecoveryProcessHeld
	}
	at := now().UTC()
	if at.IsZero() {
		return zero, errors.New("discard clock unavailable")
	}
	auditID := uuid.NewString()
	effect, err := t.releaseDiscardedTmpdirCustody(ctx, row, release, auditID)
	if err != nil {
		return zero, err
	}
	// The reserved writer serializes this transaction, and findHeldTmpdirRow
	// already proved the row leased. This is not lease authority: the update
	// repeats the held row's exact identity and saved grant, never liveness.
	result, err := t.tx.ExecContext(ctx, `UPDATE task_queue SET status='failed',terminal_at=?,lease_expires_at=NULL,
		external_effect_recovery_state='out_of_scope',external_effect_recovery_reason=NULL,external_effect_recovery_grant=NULL
		WHERE id=? AND lease_generation=? AND external_effect_recovery_state='held'
		AND external_effect_recovery_reason=? AND external_effect_recovery_workspace_kind=? AND external_effect_recovery_grant=?`,
		formatTime(at), row.id, row.generation, public.TmpdirRecoveryHoldReason, public.ExternalEffectWorkspaceTmpdir, row.saved)
	if err != nil {
		return zero, err
	}
	if err = requireRowsAffected(result, "discard held tmpdir recovery row", storage.ErrTmpdirRecoveryConflict); err != nil {
		return zero, err
	}
	audit := public.WorkspaceRecoveryDiscardAudit{AuditID: auditID, OperationID: p.OperationID, Provider: "weft-local",
		LeaseFingerprint: p.LeaseFingerprint, LeaseGeneration: p.ExpectedLeaseGeneration, Actor: actor, ActorSource: "local_os_project_owner",
		Reason: p.Reason, RecordedAt: at, TaskID: row.task, RunID: row.run, HoldReason: row.reason, RuntimeLocator: *row.grant.RuntimeLocator,
		Disposition: "operator_discarded", QueueStatus: "failed", TaskEffect: effect}
	r := public.WorkspaceRecoveryDiscardHeldResult{Audit: audit}
	receipt, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	if _, err = public.DecodeWorkspaceRecoveryDiscardHeldResult(receipt); err != nil {
		return zero, err
	}
	if _, err = t.tx.ExecContext(ctx, `INSERT INTO tmpdir_recovery_discards(operation_id,intent_digest,audit_id,queue_id,task_id,run_id,
		lease_generation,lease_fingerprint,original_grant_json,runtime_locator,actor,actor_source,reason,recorded_at,receipt_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, p.OperationID, intent, auditID, row.id, row.task, row.run, row.grant.Generation,
		p.LeaseFingerprint, row.saved, audit.RuntimeLocator, actor, audit.ActorSource, p.Reason, formatTime(at), string(receipt)); err != nil {
		return zero, err
	}
	return r, recordTmpdirDiscardHistory(ctx, t.tx, row.task, actor, "tmpdir recovery discard operation="+p.OperationID+": "+p.Reason)
}

// replayTmpdirRecoveryDiscard returns the committed receipt for an exact
// retry and refuses the same operation identifier with any other intent.
func (t *txStore) replayTmpdirRecoveryDiscard(ctx context.Context, operation, intent string) (public.WorkspaceRecoveryDiscardHeldResult, bool, error) {
	var zero public.WorkspaceRecoveryDiscardHeldResult
	var priorIntent, receipt string
	err := t.tx.QueryRowContext(ctx, `SELECT intent_digest,receipt_json FROM tmpdir_recovery_discards WHERE operation_id=?`, operation).Scan(&priorIntent, &receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	if priorIntent != intent {
		return zero, false, storage.ErrTmpdirRecoveryConflict
	}
	r, err := public.DecodeWorkspaceRecoveryDiscardHeldResult(json.RawMessage(receipt))
	if err != nil {
		return zero, false, err
	}
	r.Replayed = true
	return r, true, nil
}

// findHeldTmpdirRow resolves the listed fingerprint to exactly one held row
// and applies the full fence: tmpdir kind, uncovered-changes reason, the
// original grant at the expected generation, and the hold's advance by one.
func (t *txStore) findHeldTmpdirRow(ctx context.Context, p public.WorkspaceRecoveryDiscardHeldParams) (heldTmpdirRow, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id,task_id,COALESCE(run_id,''),project_root,status,COALESCE(leased_by,''),
		COALESCE(external_effect_recovery_workspace_kind,''),COALESCE(external_effect_recovery_reason,''),
		COALESCE(external_effect_recovery_grant,''),lease_generation
		FROM task_queue WHERE external_effect_recovery_state='held' ORDER BY id`)
	if err != nil {
		return heldTmpdirRow{}, err
	}
	defer func() { _ = rows.Close() }()
	var matches []heldTmpdirRow
	for rows.Next() {
		var r heldTmpdirRow
		if err := rows.Scan(&r.id, &r.task, &r.run, &r.root, &r.status, &r.owner, &r.kind, &r.reason, &r.saved, &r.generation); err != nil {
			return heldTmpdirRow{}, err
		}
		if json.Unmarshal([]byte(r.saved), &r.grant) != nil || r.grant.QueueID != r.id || r.grant.Generation <= 0 {
			continue
		}
		fingerprint, err := public.OutsideDecisionLeaseDigest("workspace_recovery", executor.LeaseRef{Token: r.id, Generation: strconv.FormatInt(r.grant.Generation, 10)})
		if err == nil && fingerprint == p.LeaseFingerprint {
			matches = append(matches, r)
		}
	}
	if err := rows.Err(); err != nil {
		return heldTmpdirRow{}, err
	}
	if len(matches) != 1 {
		return heldTmpdirRow{}, storage.ErrTmpdirRecoveryConflict
	}
	r := matches[0]
	g := r.grant
	if r.status != queueStatusLeased || r.kind != public.ExternalEffectWorkspaceTmpdir || r.reason != public.TmpdirRecoveryHoldReason ||
		g.WorkspaceKind == nil || *g.WorkspaceKind != public.ExternalEffectWorkspaceTmpdir ||
		g.RuntimeLocator == nil || !public.ValidWorkspaceRecoveryPath(*g.RuntimeLocator) ||
		g.TaskID != r.task || g.RunID != r.run || g.Source != r.root || g.Owner != r.owner ||
		strconv.FormatInt(g.Generation, 10) != p.ExpectedLeaseGeneration || r.generation != g.Generation+1 {
		return heldTmpdirRow{}, storage.ErrTmpdirRecoveryConflict
	}
	return r, nil
}

// releaseDiscardedTmpdirCustody frees the original acquisition's claim, lock
// and work session so the task can be redispatched. A live successor row or a
// task outside work states keeps its custody untouched.
func (t *txStore) releaseDiscardedTmpdirCustody(ctx context.Context, row heldTmpdirRow, release storage.SchedulerDispatchRelease, auditID string) (string, error) {
	if strings.TrimSpace(row.task) == "" {
		return "no_task", nil
	}
	task, err := t.GetTask(ctx, row.task)
	if errors.Is(err, model.ErrNotFound) {
		return "no_task", nil
	}
	if err != nil {
		return "", err
	}
	var successors int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE task_id=? AND id<>? AND status IN ('pending','leased')
		AND external_effect_recovery_state<>'held'`, row.task, row.id).Scan(&successors); err != nil {
		return "", err
	}
	if successors != 0 {
		return "successor", nil
	}
	work := false
	for _, status := range workStateAllowlist {
		work = work || task.Status == status
	}
	if !work {
		return "unchanged", nil
	}
	var exclusive int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE id=? AND `+poolTaskExclusiveSQL("task_queue.task_id"), row.id).Scan(&exclusive); err != nil {
		return "", err
	}
	if exclusive != 1 {
		return "", storage.ErrTmpdirRecoveryConflict
	}
	session, err := t.originalGrantSession(ctx, row)
	if err != nil {
		return "", err
	}
	if task.ClaimedBy == "" && task.LockedBy == "" && session == "" {
		return "unchanged", nil
	}
	root, err := t.discardedGrantLockRoot(ctx, row)
	if err != nil {
		return "", err
	}
	custody := originalGrantCustody{TaskID: row.task, Root: root, QueueID: row.id, Generation: strconv.FormatInt(row.grant.Generation, 10),
		Worker: row.grant.Owner, RunID: row.run, SessionID: session}
	metadata := map[string]string{"tmpdir_recovery_discard_audit_id": auditID}
	operatorCtx := context.WithValue(ctx, tmpdirDiscardLockKey{}, tmpdirDiscardGrant{queueID: row.id, generation: row.grant.Generation})
	if err = t.releaseOriginalGrantCustody(ctx, operatorCtx, task, custody, release, metadata, storage.ErrTmpdirRecoveryConflict); err != nil {
		return "", err
	}
	return "released", nil
}

// tmpdirDiscardLockKey is private, transaction-local authority from the
// audited held-tmpdir discard. It names the discarded grant whose exact
// completion lock may be retired while its process drain stays unproven.
type tmpdirDiscardLockKey struct{}

type tmpdirDiscardGrant struct {
	queueID    string
	generation int64
}

// tmpdirDiscardLockAuthorized admits retirement of the discarded grant's own
// lock only when every unproven process hold on the task belongs to that grant
// and an operator has already accepted it through audited release-hold.
func tmpdirDiscardLockAuthorized(ctx context.Context, q queueSQL, want CompletionLock) bool {
	grant, ok := ctx.Value(tmpdirDiscardLockKey{}).(tmpdirDiscardGrant)
	if !ok || grant.queueID != want.QueueID || grant.generation != want.Generation {
		return false
	}
	var others int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM worker_process_holds WHERE task_id=? AND material_state='unknown'
		AND NOT (queue_id=? AND lease_generation=? AND capacity_state='operator_released_unproven')`,
		want.TaskID, want.QueueID, want.Generation).Scan(&others)
	return err == nil && others == 0
}

// discardedGrantLockRoot returns the acquisition root recorded by the
// discarded grant's own completion lock. That root is the worker's registered
// root, which may differ from the row's scope, so it must admit the row under
// the shared root rule, exactly as release-hold admits its hold's root.
func (t *txStore) discardedGrantLockRoot(ctx context.Context, row heldTmpdirRow) (string, error) {
	lock, err := ReadCompletionLock(ctx, t, row.task)
	if err != nil || lock == nil || lock.QueueID != row.id || lock.Generation != row.grant.Generation {
		return row.root, err
	}
	acquisition := storage.CanonicalQueueRoot(lock.Root)
	if !storage.LeaseRootAdmits(acquisition, storage.QueueSessionRoot(acquisition, row.root)) {
		return "", storage.ErrTmpdirRecoveryConflict
	}
	return lock.Root, nil
}

// originalGrantSession finds the single active daemon work session bound to
// the original acquisition. More than one is ambiguous and refused.
func (t *txStore) originalGrantSession(ctx context.Context, row heldTmpdirRow) (string, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id FROM work_sessions WHERE task_id=? AND status='active'
		AND json_valid(metadata_json) AND json_extract(metadata_json,'$.lease_queue_row_id')=?
		AND json_extract(metadata_json,'$.lease_generation')=? ORDER BY id`, row.task, row.id, strconv.FormatInt(row.grant.Generation, 10))
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch len(ids) {
	case 0:
		return "", nil
	case 1:
		return ids[0], nil
	default:
		return "", storage.ErrTmpdirRecoveryConflict
	}
}

func recordTmpdirDiscardHistory(ctx context.Context, tx *sql.Tx, task, actor, reason string) error {
	var status string
	err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", task).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // A queue-only payload has no task history; the audit row remains.
	}
	if err != nil {
		return err
	}
	_, err = createStatusTransition(ctx, tx, model.CreateStatusTransition{TaskID: task, FromStatus: status, ToStatus: status, ChangedBy: actor, Reason: reason})
	return err
}
