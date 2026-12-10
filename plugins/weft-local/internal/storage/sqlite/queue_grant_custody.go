package sqlite

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// originalGrantCustody names the one original acquisition whose task custody
// an audited operator decision retires. Worker is the acknowledged grant owner.
type originalGrantCustody struct {
	TaskID, Root, QueueID, Generation, Worker, RunID, SessionID string
}

// releaseOriginalGrantCustody retires the original acquisition's completion
// lock, claim and exact work session inside the caller's transaction. The
// caller owns eligibility; operatorCtx carries any lock-retirement authority,
// and every ownership mismatch returns conflict without inferring ownership.
func (t *txStore) releaseOriginalGrantCustody(ctx, operatorCtx context.Context, task *model.Task, c originalGrantCustody, release storage.SchedulerDispatchRelease, sessionMetadata map[string]string, conflict error) error {
	lock, err := ReadCompletionLock(ctx, t, c.TaskID)
	if err != nil {
		return err
	}
	if lock != nil {
		want, err := CompletionLockFor(c.TaskID, lock.LockerID, c.Root, executor.LeaseRef{Token: c.QueueID, Generation: c.Generation})
		if err != nil {
			return err
		}
		if *lock != want || task.LockedBy != lock.LockerID {
			return conflict
		}
		if err = ClearCompletionLock(operatorCtx, t, want, true, false); err != nil {
			return err
		}
	} else if task.LockedBy != "" {
		return conflict
	}
	if task.ClaimedBy != "" {
		if release == nil {
			return errors.New("audited claim release required")
		}
		// Before a completion lock exists, the acknowledged original grant
		// still fences its claimant. Never infer ownership from a worker label.
		if (lock == nil && task.ClaimedBy != c.Worker) || (lock != nil && task.ClaimedBy != lock.LockerID) {
			return conflict
		}
		if err = release(operatorCtx, t, c.TaskID, task.ClaimedBy); err != nil {
			return err
		}
	}
	// Close only a session carrying this exact acquisition, never a successor.
	if c.SessionID != "" {
		session, err := t.GetWorkSession(ctx, c.SessionID)
		if err != nil {
			return err
		}
		if session.Status == model.WorkSessionStatusActive {
			m := session.Metadata
			if m["run_id"] != c.RunID || m["lease_queue_row_id"] != c.QueueID || m["lease_generation"] != c.Generation || m["lease_worker_id"] != c.Worker {
				return conflict
			}
			if _, err = t.EndWorkSession(ctx, c.SessionID, model.EndWorkSession{Status: model.WorkSessionStatusRevoked, Metadata: sessionMetadata}); err != nil {
				return err
			}
		}
	}
	return nil
}
