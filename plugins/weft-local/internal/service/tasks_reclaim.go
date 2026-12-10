package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (s *TaskService) ReclaimTimedOutTasks(ctx context.Context, timeout time.Duration) (int, error) {
	report, err := s.ReclaimTimedOutTasksWithReport(ctx, timeout)
	return report.Reclaimed, err
}

type TaskLifecycleSweepReport struct {
	Reclaimed     int
	MalformedRows int
}

func (s *TaskService) ReclaimTimedOutTasksWithReport(ctx context.Context, timeout time.Duration) (TaskLifecycleSweepReport, error) {
	cutoff := time.Now().Add(-timeout)
	timedOutStore, hasTimedOutQuery := s.deps.CRUD.Store.(storage.TimedOutClaimStore)
	report := TaskLifecycleSweepReport{}
	if malformedStore, ok := s.deps.CRUD.Store.(storage.TaskLifecycleMalformedStore); ok {
		count, err := malformedStore.CountMalformedTaskLifecycleRows(ctx)
		if err != nil {
			return report, fmt.Errorf("counting malformed task lifecycle rows: %w", err)
		}
		report.MalformedRows = count
		if count > 0 {
			s.logger.Warn("malformed task lifecycle rows detected", "count", count)
		}
	}

	var tasks []model.Task
	var err error
	if hasTimedOutQuery {
		tasks, err = timedOutStore.ListReclaimableClaimedTasks(ctx, cutoff)
		if err != nil {
			return report, fmt.Errorf("listing reclaimable claimed tasks: %w", err)
		}
	} else {
		// List all owned-status tasks; both can carry stale claims.
		tasks, err = s.deps.CRUD.Store.ListTasks(ctx, storage.TaskFilter{Status: model.TaskStatusClaimed})
		if err != nil {
			return report, fmt.Errorf("listing claimed tasks: %w", err)
		}
		inProgress, err := s.deps.CRUD.Store.ListTasks(ctx, storage.TaskFilter{Status: model.TaskStatusInProgress})
		if err != nil {
			return report, fmt.Errorf("listing in_progress tasks: %w", err)
		}
		tasks = append(tasks, inProgress...)
	}

	for _, task := range tasks {
		if !hasTimedOutQuery {
			// A non-nil claim timestamp after the cutoff means the claim is
			// still fresh. A nil ClaimedAt is NOT a freshness signal: claimed
			// tasks always carry a timestamp, but in_progress tasks (also swept
			// here) may legitimately have a nil ClaimedAt, so they must fall
			// through to the progress-recency check below. This mirrors the SQL
			// path's `(claimed_at IS NULL OR claimed_at <= ?)` predicate so both
			// reclaim paths agree.
			if task.ClaimedAt != nil && task.ClaimedAt.After(cutoff) {
				// Not timed out yet.
				continue
			}

			// Check for recent progress that would reset the timeout. We only
			// need to know whether ANY progress entry exists after the cutoff,
			// so push the filter into the store (logged_after + limit 1) instead
			// of fetching the task's entire progress history and scanning for
			// the latest timestamp in Go — that scaled with history length for a
			// single boolean answer.
			if s.deps.Audit.Progress != nil {
				entries, err := s.deps.Audit.Progress.ListTaskProgress(ctx, storage.TaskProgressFilter{
					TaskID:      task.ID,
					LoggedAfter: cutoff,
					Limit:       1,
				})
				if err != nil {
					return report, fmt.Errorf("checking progress for task %s: %w", task.ID, err)
				}
				if len(entries) > 0 {
					// At least one progress entry after the cutoff -> not stale.
					continue
				}
			}
		}

		// Task is stale -- revert to todo.
		patch := clearClaimPatch(model.TaskStatusTodo, task.Status, task.UpdatedAt)
		var recorded bool
		reason := "claim timeout (no progress within timeout period)"
		patch.audit = storage.TaskLifecycleAudit{ChangedBy: model.SystemAgentID, ChangeReason: &reason, StatusHistoryRecorded: &recorded}
		_, err := s.updateTaskLifecycle(ctx, task.ID, patch)
		if err != nil {
			if errors.Is(err, model.ErrConflict) {
				// Another writer changed the task after we listed it. Skip it.
				continue
			}
			return report, fmt.Errorf("reclaiming task %s: %w", task.ID, err)
		}

		// Log the status transition.
		if !recorded {
			_ = s.taskAuditor().logTransition(ctx, task.ID, task.Status, model.TaskStatusTodo, model.SystemAgentID, reason)
		}

		// Create work log entry.
		s.taskAuditor().logWorkEvent(ctx, task.ID, model.SystemAgentID, model.WorkLogEventRelease, fmt.Sprintf("auto-released: claim by %q timed out", task.ClaimedBy))

		report.Reclaimed++
	}

	return report, nil
}

// StartClaimTimeoutChecker starts a background goroutine that periodically
// checks for stale claims and reverts them. It runs every `interval` and
// considers claims older than `timeout` with no recent progress as stale.
// The goroutine exits when ctx is cancelled.
func (s *TaskService) StartClaimTimeoutChecker(ctx context.Context, interval, timeout time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := s.ReclaimTimedOutTasks(ctx, timeout); err != nil {
					s.logger.Warn("failed to reclaim timed out tasks", "error", err)
				}
			}
		}
	}()
}
