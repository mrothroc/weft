package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// RecoverSchedulerPoolRun is shared by first-pass reconciliation and provider
// grant admission. The existing native writer must already be reserved. Expiry
// fences the exact grant; it is not process-death or terminal-report evidence.
func (t *txStore) RecoverSchedulerPoolRun(ctx context.Context, run string, now func() time.Time, release storage.SchedulerDispatchRelease) error {
	var id, task, root, status, owner, key, effectState string
	var generation int64
	var expiry sql.NullString
	var originalGeneration sql.NullInt64
	err := t.tx.QueryRowContext(ctx, `SELECT q.id,q.task_id,q.project_root,q.status,COALESCE(q.leased_by,''),
		q.lease_generation,q.lease_expires_at,q.admission_key,q.external_effect_recovery_state,
		`+effectOriginalGenerationSQL("q.external_effect_recovery_grant")+` FROM task_queue q
		WHERE q.run_id=? AND EXISTS(SELECT 1 FROM dispatch_lifecycle_receipts r WHERE r.authority_kind='submission'
		AND r.run_id=q.run_id AND r.effect_kind='scheduler_transfer')`, run).Scan(&id, &task, &root, &status, &owner, &generation, &expiry, &key, &effectState, &originalGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "leased" {
		return nil
	}
	if effectState == "evidence_required" || effectState == "held" {
		return nil
	}
	if !expiry.Valid {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	deadline, err := timefmt.Parse(expiry.String)
	if err != nil {
		return err
	}
	at := now().UTC()
	if at.Before(deadline) {
		return nil
	}
	// An expired tmpdir run's retained allocation may hold uncovered work: hold
	// it in the shared tmpdir held shape instead of returning it to pending.
	// The hold re-dispatches nothing and leaves the task, its claim, completion
	// lock and sessions for the operator, so it needs no transfer, release or
	// task fence; its authority is the exact expired grant the writer fences.
	if tmpdirHeld, err := holdExpiredTmpdirRunInTx(ctx, t.tx, id, at); err != nil || tmpdirHeld {
		return err
	}
	if release == nil {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	var originRaw []byte
	if err = t.tx.QueryRowContext(ctx, "SELECT scheduler_origin FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND run_id=?", run).Scan(&originRaw); err != nil {
		return err
	}
	transfer, err := daemonproto.DecodeSchedulerDispatchTransferReceipt(originRaw)
	if err != nil {
		return err
	}
	queueRoot := storage.CanonicalQueueRoot(transfer.Binding.RepoRoot)
	if transfer.Binding.ProviderAdmissionKey != key || transfer.Binding.TaskID != task || storage.QueueSessionRoot(queueRoot, root) != queueRoot {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	var foreign int
	if err = t.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM adhoc_task_guards WHERE task_id=?)+(SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=? AND `+dispatchTaskHeldSQL("")+`)`, task, task).Scan(&foreign); err != nil {
		return err
	}
	if foreign != 0 {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	current, err := t.GetTask(ctx, task)
	if err != nil {
		return err
	}
	if current.ClaimedBy != "" && current.ClaimedBy != owner {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	authorityGeneration := generation
	var held bool
	if originalGeneration.Valid {
		if effectState != "pre_entry_verified" || originalGeneration.Int64 != generation-1 {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		authorityGeneration = originalGeneration.Int64
		err = t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_process_holds
			WHERE queue_id=? AND lease_generation=? AND capacity_state='held')`, id, authorityGeneration).Scan(&held)
	} else {
		held, err = t.PreserveUnknownGrantDebt(ctx, id, at)
	}
	if err != nil {
		return err
	}
	if held {
		return nil
	}
	lock, err := ReadCompletionLock(ctx, t, task)
	if err != nil {
		return err
	}
	if lock != nil {
		want, err := CompletionLockFor(task, owner, queueRoot, executor.LeaseRef{Token: id, Generation: strconv.FormatInt(authorityGeneration, 10)})
		if err != nil {
			return err
		}
		actual := *lock
		actual.Root = storage.CanonicalQueueRoot(actual.Root)
		if actual != want {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if err = ClearCompletionLock(ctx, t, *lock, true, false); err != nil {
			return err
		}
	} else if current.LockedBy != "" {
		return &LegacyCompletionLockError{task, current.LockedBy}
	}
	next := "pending"
	work := false
	for _, allowed := range workStateAllowlist {
		work = work || current.Status == allowed
	}
	if !work && current.Status != model.TaskStatusBlocked {
		next = "failed"
	}
	advance, guard, args := leaseGenerationAdvance("lease_generation", math.MaxInt64-1)
	expired, expiredArgs := leaseExpiredPredicate(executor.LeaseRef{Token: id, Generation: strconv.FormatInt(generation, 10)}, generation, at)
	values := append([]any{next}, expiredArgs...)
	query := `UPDATE task_queue SET status=?,lease_expires_at=NULL WHERE ` + expired
	if !originalGeneration.Valid {
		query = `UPDATE task_queue SET status=?,lease_expires_at=NULL,` + advance + ` WHERE ` + expired + ` AND ` + guard
		values = append(values, args...)
	}
	result, err := t.tx.ExecContext(ctx, query, values...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
	}
	if work && current.ClaimedBy != "" {
		if err = release(ctx, t, task, owner); err != nil {
			return err
		}
	}
	for offset := 0; ; offset += 100 {
		sessions, err := t.ListWorkSessions(ctx, storage.WorkSessionFilter{TaskID: task, Limit: 100, Offset: offset})
		if err != nil {
			return err
		}
		for _, session := range sessions {
			m := session.Metadata
			if session.Status == model.WorkSessionStatusActive && m["run_id"] == run && m["lease_queue_row_id"] == id && m["lease_generation"] == strconv.FormatInt(authorityGeneration, 10) && m["lease_worker_id"] == owner &&
				storage.CanonicalQueueRoot(session.RepoRoot) == queueRoot {
				if _, err = t.EndWorkSession(ctx, session.ID, model.EndWorkSession{Status: model.WorkSessionStatusRevoked, Metadata: map[string]string{"lease_loss_reason": "expired", "lease_loss_observed_at": formatTime(at)}}); err != nil {
					return err
				}
			}
		}
		if len(sessions) < 100 {
			break
		}
	}
	return nil
}
