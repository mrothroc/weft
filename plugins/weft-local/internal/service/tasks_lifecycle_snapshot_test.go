package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestClaimClearingTransitionsHonourExpectedSnapshot pins the typed commands'
// ExpectedUpdatedAt field on every claim-clearing lifecycle write. Silently
// dropping the field lets a stale snapshot overwrite a concurrent change.
func TestClaimClearingTransitionsHonourExpectedSnapshot(t *testing.T) {
	type pauseFn func(svc *TaskService, ctx context.Context, id string, at time.Time) error
	paths := map[string]struct {
		atomic bool
		run    pauseFn
	}{
		"escalate": {false, func(svc *TaskService, ctx context.Context, id string, at time.Time) error {
			_, err := svc.EscalateTask(ctx, id, TaskClaimClearIntent{Reason: "snapshot check", ExpectedUpdatedAt: &at})
			return err
		}},
		"block": {false, func(svc *TaskService, ctx context.Context, id string, at time.Time) error {
			_, err := svc.BlockTask(ctx, id, TaskClaimClearIntent{Reason: "snapshot check", ExpectedUpdatedAt: &at})
			return err
		}},
		"atomic_pause": {true, func(svc *TaskService, ctx context.Context, id string, at time.Time) error {
			_, err := svc.PauseTask(ctx, id, TaskPauseCommand{Reason: "snapshot check", ExpectedUpdatedAt: &at})
			return err
		}},
	}
	for name, path := range paths {
		for _, stale := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "/stale", false: "/fresh"}[stale], func(t *testing.T) {
				svc, store := newPluginTestTaskService(t)
				if path.atomic {
					svc = NewTaskService(DepsFromFullStore(store), WithEscalationPauseStore(store))
				}
				ctx := context.Background()
				task, err := svc.Create(ctx, model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "snapshot"})
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				if _, err := svc.Claim(ctx, task.ID, "snapshot-agent"); err != nil {
					t.Fatalf("Claim: %v", err)
				}
				working, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "working", ClaimedBy: "snapshot-agent"})
				if err != nil {
					t.Fatalf("Transition in_progress: %v", err)
				}
				snapshot := working.UpdatedAt
				if stale {
					title := "concurrent edit"
					if _, err := svc.UpdateData(ctx, task.ID, TaskDataUpdate{Fields: TaskDataFields{Title: &title}}); err != nil {
						t.Fatalf("concurrent Update: %v", err)
					}
				}
				err = path.run(svc, ctx, task.ID, snapshot)
				after, getErr := svc.Get(ctx, task.ID)
				if getErr != nil {
					t.Fatalf("Get: %v", getErr)
				}
				if stale {
					if !errors.Is(err, model.ErrConflict) || after.Status != model.TaskStatusInProgress {
						t.Fatalf("stale snapshot: err = %v, status = %q; want ErrConflict and unchanged in_progress", err, after.Status)
					}
					return
				}
				if err != nil || after.Status == model.TaskStatusInProgress {
					t.Fatalf("fresh snapshot: err = %v, status = %q; want the transition applied", err, after.Status)
				}
			})
		}
	}
}

// TestUpdateAndApplyLifecycleHonourExpectedSnapshot covers the two remaining
// typed command entry points: a data update and a raw lifecycle patch.
func TestUpdateAndApplyLifecycleHonourExpectedSnapshot(t *testing.T) {
	blocked := model.TaskStatusBlocked
	paths := map[string]struct {
		run     func(svc *TaskService, ctx context.Context, id string, at time.Time) error
		applied func(after *model.Task) bool
	}{
		"update": {func(svc *TaskService, ctx context.Context, id string, at time.Time) error {
			title := "snapshot write"
			_, err := svc.UpdateData(ctx, id, TaskDataUpdate{Fields: TaskDataFields{Title: &title}, ExpectedUpdatedAt: &at})
			return err
		}, func(after *model.Task) bool { return after.Title == "snapshot write" }},
		"apply_lifecycle": {func(svc *TaskService, ctx context.Context, id string, at time.Time) error {
			_, err := svc.ApplyTaskLifecycle(ctx, id, TaskLifecycleCommand{Status: &blocked, Reason: "snapshot check", ExpectedUpdatedAt: &at})
			return err
		}, func(after *model.Task) bool { return after.Status == model.TaskStatusBlocked }},
	}
	for name, path := range paths {
		for _, stale := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "/stale", false: "/fresh"}[stale], func(t *testing.T) {
				svc, store := newPluginTestTaskService(t)
				ctx := context.Background()
				task, err := svc.Create(ctx, model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "snapshot"})
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				snapshot := task.UpdatedAt
				if stale {
					desc := "concurrent edit"
					if _, err := svc.UpdateData(ctx, task.ID, TaskDataUpdate{Fields: TaskDataFields{Description: &desc}}); err != nil {
						t.Fatalf("concurrent Update: %v", err)
					}
				}
				err = path.run(svc, ctx, task.ID, snapshot)
				after, getErr := svc.Get(ctx, task.ID)
				if getErr != nil {
					t.Fatalf("Get: %v", getErr)
				}
				if stale {
					if !errors.Is(err, model.ErrConflict) || path.applied(after) {
						t.Fatalf("stale snapshot: err = %v, applied = %v; want ErrConflict and no write", err, path.applied(after))
					}
					return
				}
				if err != nil || !path.applied(after) {
					t.Fatalf("fresh snapshot: err = %v, applied = %v; want the write applied", err, path.applied(after))
				}
			})
		}
	}
}
