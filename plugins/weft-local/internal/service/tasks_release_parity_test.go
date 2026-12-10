package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// TestRelease_CoordinatorOverride_CanReleaseAnyHeldClaim verifies that the
// coordinator sentinel (*coordinator*) can release a task held by any owner.
// Parity with host internal/service/tasks_lifecycle.go Release.
func TestRelease_CoordinatorOverride_CanReleaseAnyHeldClaim(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Held task"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, "owner-agent"); err != nil {
		t.Fatalf("Claim by owner: %v", err)
	}

	// Coordinator override: *coordinator* can release ANY held claim without
	// being the owner.
	released, err := svc.Release(ctx, task.ID, taskpolicy.CoordinatorAgentID, "coordinator override")
	if err != nil {
		t.Fatalf("coordinator release of held claim must succeed, got: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Errorf("status after coordinator release = %q, want todo", released.Status)
	}
	if released.ClaimedBy != "" {
		t.Errorf("claimed_by after coordinator release = %q, want empty", released.ClaimedBy)
	}
}

// TestRelease_CoordinatorOverride_CanReleaseNormalUnclaimedTask verifies that
// *coordinator* can release a todo (initial-state, unclaimed) task — an
// administrative recovery path that normal agents cannot use.
// Parity with host Release: empty claim on initial state + coordinator override
// allows release.
func TestRelease_CoordinatorOverride_CanReleaseTodoTask(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Unclaimed task"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// The task is in 'todo' with empty claimed_by — not a stale claim.
	// Normal agents cannot release it; *coordinator* can.
	_, normalErr := svc.Release(ctx, task.ID, "normal-agent", "trying to release todo")
	if normalErr == nil {
		t.Fatal("normal agent releasing a todo task must be rejected")
	}
	if !errors.Is(normalErr, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid for normal agent release of todo, got: %v", normalErr)
	}

	// Coordinator can release a todo task for administrative recovery.
	released, err := svc.Release(ctx, task.ID, taskpolicy.CoordinatorAgentID, "admin recovery")
	if err != nil {
		t.Fatalf("coordinator release of todo task must succeed, got: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Errorf("status after coordinator release of todo = %q, want todo", released.Status)
	}
}

// TestRelease_StaleClaim_InProgress_RecoverableByAnyAgent verifies that a task
// in status=in_progress with an empty claimed_by (stale claim) is recoverable
// by any agent. This is the core of isRecoverableStaleClaim.
func TestRelease_StaleClaim_InProgress_RecoverableByAnyAgent(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	taskID := seedStuckInProgressTask(t, svc, store, projectID)

	// Any agent (not just coordinator) can recover an in_progress stale claim.
	released, err := svc.Release(ctx, taskID, "any-agent", "recovering stale in_progress")
	if err != nil {
		t.Fatalf("any agent must be able to recover stale in_progress, got: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Errorf("status = %q, want todo", released.Status)
	}
}

// TestRelease_StaleClaim_Claimed_RecoverableByAnyAgent verifies that a task
// in status=claimed with an empty claimed_by (stale claim) is recoverable
// by any agent.
func TestRelease_StaleClaim_Claimed_RecoverableByAnyAgent(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Stale claimed"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Plant a stale claimed row: status='claimed' but empty claimed_by.
	// Must use sqlitetest.ForceTaskStatus to bypass the v31 DB-level CHECK.
	sqlitetest.ForceTaskStatus(t, store, task.ID, "claimed", "")

	// Any agent can recover.
	released, err := svc.Release(ctx, task.ID, "recovery-agent", "recovering stale claimed")
	if err != nil {
		t.Fatalf("any agent must recover stale claimed task, got: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Errorf("status = %q, want todo", released.Status)
	}
}

// TestRelease_TodoTask_NonCoordinator_Rejected verifies that an unclaimed todo
// task (empty claimed_by, initial state) is NOT releasable by a non-coordinator.
// This guards that isRecoverableStaleClaim does NOT incorrectly treat normal
// todo tasks as stale claims.
func TestRelease_TodoTask_NonCoordinator_Rejected(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Todo task"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	_ = store

	_, err = svc.Release(ctx, task.ID, "non-coordinator", "trying to release todo")
	if err == nil {
		t.Fatal("non-coordinator must not release a todo task")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

// TestIsRecoverableStaleClaim_SDLCFallback verifies the helper directly.
func TestIsRecoverableStaleClaim_SDLCFallback(t *testing.T) {
	tests := []struct {
		status model.TaskStatus
		want   bool
	}{
		{model.TaskStatusClaimed, true},
		{model.TaskStatusInProgress, true},
		{model.TaskStatusTodo, false},
		{model.TaskStatusCompleted, false},
		{model.TaskStatusCancelled, false},
		{model.TaskStatusBlocked, false},
		{model.TaskStatusNeedsDesign, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			task := &model.Task{Status: tt.status}
			got := isRecoverableStaleClaim(task)
			if got != tt.want {
				t.Errorf("isRecoverableStaleClaim(%q) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

// The coordinator-sentinel and claim-override helpers moved to the
// plugins/weft-local/internal/taskpolicy package (single source of truth for
// the "*coordinator*" value). Their unit coverage lives in
// taskpolicy/coordinator_test.go. The end-to-end coordinator-override behavior
// remains covered here by TestRelease_CoordinatorOverride_* above, which
// exercises the privilege through TaskService.Release.
