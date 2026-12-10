package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ResumeLeaseBinding is durable correlation, never a substitute for row authority.
// An empty SessionID deliberately attaches no session cleanup to this execution.
type ResumeLeaseBinding struct {
	TaskID, SessionID string
	Run               executor.RunBinding
}

// RebindLease checks the checkpoint and renews the exact still-owned grant in
// one write transaction. It never creates an execution or a work session.
func (l *SQLiteTaskLeaser) RebindLease(ctx context.Context, ref executor.LeaseRef, executionID string) (worker.LeaseRenewal, ResumeLeaseBinding, error) {
	return l.rebindLease(ctx, ref, executionID, nil)
}
func (l *SQLiteTaskLeaser) rebindLease(ctx context.Context, ref executor.LeaseRef, executionID string, observe func(*sql.Tx, string) error) (worker.LeaseRenewal, ResumeLeaseBinding, error) {
	var reader queueSQL = l.db
	refusal := func(err error) (worker.LeaseRenewal, ResumeLeaseBinding, error) {
		binding := executor.LeaseBinding{ExecutionID: executionID, Lease: ref}
		// Correlation only: this lookup never authorizes re-bind or a write.
		_ = reader.QueryRowContext(ctx, `SELECT task_id FROM task_queue WHERE id=?`, ref.Token).Scan(&binding.TaskID)
		reason, checkErr := l.checkLeaseRefSQL(ctx, ref, reader)
		if checkErr != nil {
			reason = executor.LeaseLossRenewalUnavailable
		} else if reason == "" {
			reason = executor.LeaseLossRenewalRefused
		}
		return worker.LeaseRenewal{}, ResumeLeaseBinding{}, l.leaseRefusal(executor.WithLeaseBinding(ctx, binding), ref, reason, err)
	}
	if err := l.legacyIdentityRefusal(ctx, reader, ref); err != nil {
		return worker.LeaseRenewal{}, ResumeLeaseBinding{}, err
	}
	generation, err := parseLeaseGeneration(ref)
	if err != nil || executionID == "" {
		return refusal(errors.New("resume requires checkpoint execution and full reference"))
	}
	tx, err := beginStoreTx(ctx, l.db, nil)
	if err != nil {
		return refusal(err)
	}
	defer func() { _ = tx.Rollback() }()
	reader = tx
	now := l.now().UTC()
	predicate, args := boundLeaseAuthorityPredicate(ctx, ref, generation, l.workerID, l.queueRoot, now)
	// A guarded first write takes SQLite's write reservation before checkpoint
	// reads, so a successor cannot slip between the authority read and renewal.
	var taskID string
	if err = tx.QueryRowContext(ctx, `UPDATE task_queue SET lease_expires_at=lease_expires_at WHERE `+predicate+` RETURNING task_id`, args...).Scan(&taskID); err != nil {
		return refusal(err)
	}
	durable, err := l.checkedSavedGrant(ctx, tx.Tx, ref, executionID, taskID)
	if err != nil {
		return refusal(err)
	}
	expiry := now.Add(l.leaseDuration)
	args = append([]any{timefmt.Format(expiry), l.boundAdmissionContract}, args...)
	result, err := tx.ExecContext(ctx, `UPDATE task_queue SET lease_expires_at=?,
		grant_acknowledgement_state=CASE WHEN NOT ? AND grant_acknowledgement_state='unacknowledged'
		THEN 'unknown' ELSE grant_acknowledgement_state END WHERE `+predicate, args...)
	if err != nil {
		return refusal(err)
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return refusal(errors.New("resume renewal not confirmed"))
	}
	if observe != nil {
		if err = observe(tx.Tx, taskID); err != nil {
			return refusal(err)
		}
	}
	if err = leaseCommitError(ctx, tx.Commit()); err != nil {
		return refusal(err)
	}
	l.mu.Lock()
	l.activeRows[ref.Token] = ref.Generation
	l.mu.Unlock()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: expiry}, durable, nil
}

// checkedSavedGrant is shared by renewal rebind and the read-only resolver.
// Checkpoint and session correlations never replace live row authority.
func (l *SQLiteTaskLeaser) checkedSavedGrant(ctx context.Context, tx *sql.Tx, ref executor.LeaseRef, executionID, taskID string) (ResumeLeaseBinding, error) {
	run, err := readQueueRun(ctx, tx, ref)
	if err != nil {
		return ResumeLeaseBinding{}, err
	}
	var checkpointTask string
	if err = tx.QueryRowContext(ctx, `SELECT task_id FROM gate_checkpoints WHERE lease_token=? AND lease_generation=? AND execution_id=?`, ref.Token, ref.Generation, executionID).Scan(&checkpointTask); err != nil || checkpointTask != taskID {
		return ResumeLeaseBinding{}, errors.New("matching durable checkpoint unavailable")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,task_id,repo_root,status,metadata_json FROM work_sessions WHERE json_extract(metadata_json,'$.lease_execution_id')=?`, executionID)
	if err != nil {
		return ResumeLeaseBinding{}, err
	}
	var sessionID string
	for rows.Next() {
		var id, sessionTask, root, status string
		var raw []byte
		if err = rows.Scan(&id, &sessionTask, &root, &status, &raw); err != nil {
			return ResumeLeaseBinding{}, errors.Join(err, rows.Close())
		}
		metadata := map[string]string{}
		if err = json.Unmarshal(raw, &metadata); err != nil {
			return ResumeLeaseBinding{}, errors.Join(err, rows.Close())
		}
		if (metadata["run_id"] != "" && metadata["run_id"] != run.RunID) || (metadata["run_attempt"] != "" && metadata["run_attempt"] != fmt.Sprint(run.Attempt)) {
			return ResumeLeaseBinding{}, errors.Join(executor.ErrInvalidRunBinding, rows.Close())
		}
		_, rootPresent := metadata["lease_root"]
		if !rootPresent || status != "active" || sessionID != "" || sessionTask != taskID || !storage.LeaseRootAdmits(l.queueRoot, storage.QueueSessionRoot(l.queueRoot, root)) || metadata["lease_worker_id"] != l.workerID || metadata["lease_root"] != l.projectRoot || metadata["lease_queue_row_id"] != ref.Token || metadata["lease_id"] != worker.LeaseID(ref) || metadata["lease_generation"] != ref.Generation {
			return ResumeLeaseBinding{}, errors.Join(errors.New("conflicting durable execution session"), rows.Close())
		}
		sessionID = id
	}
	if err = rows.Err(); err != nil {
		return ResumeLeaseBinding{}, errors.Join(err, rows.Close())
	}
	if err = rows.Close(); err != nil {
		return ResumeLeaseBinding{}, err
	}

	return ResumeLeaseBinding{TaskID: taskID, SessionID: sessionID, Run: run}, nil
}

// ResolveRunBinding reads a saved still-live grant without renewing it or
// allocating an acquisition. It shares the exact rebind checkpoint/session checks.
func (l *SQLiteTaskLeaser) ResolveRunBinding(ctx context.Context, binding executor.LeaseBinding) (executor.RunBinding, error) {
	if err := l.legacyIdentityRefusal(ctx, l.db, binding.Lease); err != nil {
		return executor.RunBinding{}, err
	}
	generation, err := parseLeaseGeneration(binding.Lease)
	if err != nil || binding.ExecutionID == "" {
		return executor.RunBinding{}, errors.New("resolver requires saved execution and exact grant")
	}
	tx, err := beginStoreTx(ctx, l.db, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return executor.RunBinding{}, err
	}
	defer func() { _ = tx.Rollback() }() // Read-only snapshot has no cleanup writes.
	predicate, args := boundLeaseAuthorityPredicate(ctx, binding.Lease, generation, l.workerID, l.queueRoot, l.now().UTC())
	var taskID string
	if err := tx.QueryRowContext(ctx, `SELECT task_id FROM task_queue WHERE `+predicate, args...).Scan(&taskID); err != nil {
		return executor.RunBinding{}, err
	}
	if binding.TaskID != "" && taskID != binding.TaskID {
		return executor.RunBinding{}, executor.ErrInvalidRunBinding
	}
	durable, err := l.checkedSavedGrant(ctx, tx.Tx, binding.Lease, binding.ExecutionID, taskID)
	if err != nil {
		return executor.RunBinding{}, err
	}
	if err := leaseCommitError(ctx, tx.Commit()); err != nil {
		return executor.RunBinding{}, err
	}
	return durable.Run, nil
}
