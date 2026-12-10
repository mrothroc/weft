package service

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func TestApplyLifecycleUpdateCompletionEffectHonorsOverrideAndClearsOnLeave(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "apply lifecycle completion effect",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)

	completedAt := time.Date(2026, 6, 10, 11, 12, 13, 0, time.UTC)
	completedAtPtr := &completedAt
	completed := model.TaskStatusCompleted
	got, err := svc.ApplyTaskLifecycle(ctx, task.ID, TaskLifecycleCommand{Status: &completed, CompletedAt: &completedAtPtr, Reason: "complete via lifecycle update", Force: true})
	if err != nil {
		t.Fatalf("ApplyLifecycleUpdate complete: %v", err)
	}
	assertCompletionLifecycleFields(t, got, model.TaskStatusCompleted, completedAtPtr)

	todo := model.TaskStatusTodo
	got, err = svc.ApplyTaskLifecycle(ctx, task.ID, TaskLifecycleCommand{Status: &todo, Reason: "reopen via lifecycle update", Force: true})
	if err != nil {
		t.Fatalf("ApplyLifecycleUpdate leave completed: %v", err)
	}
	assertCompletionLifecycleFields(t, got, model.TaskStatusTodo, nil)
}

func TestReconcileRemoteLifecycleCompletionEffectHonorsOverrideAndClearsOnLeave(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "remote lifecycle completion effect",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)

	completedAt := time.Date(2026, 6, 11, 12, 13, 14, 0, time.UTC)
	got, err := svc.ReconcileRemoteLifecycle(ctx, task.ID, RemoteLifecycleTarget{
		Status:      model.TaskStatusCompleted,
		Actor:       "remote-agent",
		CompletedAt: &completedAt,
		UpdatedAt:   completedAt,
	}, taskpolicy.CoordinatorAgentID, RemoteLifecycleMetadata{Reason: "remote completed"})
	if err != nil {
		t.Fatalf("ReconcileRemoteLifecycle complete: %v", err)
	}
	assertCompletionLifecycleFields(t, got, model.TaskStatusCompleted, &completedAt)

	got, err = svc.ReconcileRemoteLifecycle(ctx, task.ID, RemoteLifecycleTarget{
		Status:    model.TaskStatusTodo,
		UpdatedAt: completedAt.Add(time.Minute),
	}, taskpolicy.CoordinatorAgentID, RemoteLifecycleMetadata{Reason: "remote reopened"})
	if err != nil {
		t.Fatalf("ReconcileRemoteLifecycle leave completed: %v", err)
	}
	assertCompletionLifecycleFields(t, got, model.TaskStatusTodo, nil)
}

func TestBatchApplyStatusTransitionCompletionEffectStampsAndClearsOnLeave(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	svc.deps.Lifecycle.LifecycleStore = nonBulkTaskLifecycleStore{TaskLifecycleStore: store}
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "batch completion effect",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)

	completed := model.TaskStatusCompleted
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{ProjectID: projectID}, model.BatchTaskUpdate{
		Status: &completed,
	}, true)
	if err != nil {
		t.Fatalf("BatchUpdate complete: %v", err)
	}
	if affected != 1 {
		t.Fatalf("BatchUpdate complete affected = %d, want 1", affected)
	}
	got, err := svc.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("Get completed: %v", err)
	}
	if got.CompletedAt == nil {
		t.Fatal("CompletedAt = nil, want batch transition to stamp completion time")
	}
	assertCompletionLifecycleFields(t, got, model.TaskStatusCompleted, got.CompletedAt)

	todo := model.TaskStatusTodo
	affected, err = svc.BatchUpdate(ctx, model.BatchTaskFilter{ProjectID: projectID}, model.BatchTaskUpdate{
		Status: &todo,
	}, true)
	if err != nil {
		t.Fatalf("BatchUpdate leave completed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("BatchUpdate leave affected = %d, want 1", affected)
	}
	got, err = svc.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("Get reopened: %v", err)
	}
	assertCompletionLifecycleFields(t, got, model.TaskStatusTodo, nil)
}

// Decision eca48821-388b-4cc6-a6dd-b42c8da6aa69 pins release/complete semantics:
// preserve assignedTo as the durable owner and clear only claimedBy, the runtime
// claim. Release reverts to todo and Complete advances to completed, but in both
// cases the durable owner (assignedTo) set at Claim survives while the runtime
// claim (claimedBy) is cleared.
func TestLifecycle_ReleaseAndComplete_PreserveAssignedTo(t *testing.T) {
	const owner = "agent-alpha"
	cases := []struct {
		name       string
		title      string
		transition func(ctx context.Context, svc *TaskService, taskID string) (*model.Task, error)
		wantStatus model.TaskStatus
	}{
		{
			name:  "release",
			title: "release preserves assigned owner",
			transition: func(ctx context.Context, svc *TaskService, taskID string) (*model.Task, error) {
				return svc.Release(ctx, taskID, owner, "manual release")
			},
			wantStatus: model.TaskStatusTodo,
		},
		{
			name:  "complete",
			title: "complete preserves assigned owner",
			transition: func(ctx context.Context, svc *TaskService, taskID string) (*model.Task, error) {
				return svc.Complete(ctx, taskID, owner, "done")
			},
			wantStatus: model.TaskStatusCompleted,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			projectID := createProjectForPluginTasks(t, store)
			ctx := context.Background()

			task, err := svc.Create(ctx, model.CreateTask{
				ProjectID: projectID,
				Title:     tc.title,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := svc.Claim(ctx, task.ID, owner); err != nil {
				t.Fatalf("Claim: %v", err)
			}

			if tc.wantStatus == model.TaskStatusCompleted {
				enterCheckedWorkForTest(t, svc, task.ID)
			}
			got, err := tc.transition(ctx, svc, task.ID)
			if err != nil {
				t.Fatalf("%s transition: %v", tc.name, err)
			}
			if got.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", got.Status, tc.wantStatus)
			}
			// Runtime claim cleared.
			if got.ClaimedBy != "" {
				t.Fatalf("ClaimedBy = %q, want empty", got.ClaimedBy)
			}
			// Durable owner preserved (decision eca48821).
			if got.AssignedTo != owner {
				t.Fatalf("AssignedTo = %q, want %q", got.AssignedTo, owner)
			}
		})
	}
}

func assertCompletionLifecycleFields(t *testing.T, task *model.Task, wantStatus model.TaskStatus, wantCompletedAt *time.Time) {
	t.Helper()
	if task.Status != wantStatus {
		t.Fatalf("Status = %q, want %q", task.Status, wantStatus)
	}
	if task.ClaimedBy != "" {
		t.Fatalf("ClaimedBy = %q, want empty", task.ClaimedBy)
	}
	if task.ClaimedAt != nil {
		t.Fatalf("ClaimedAt = %v, want nil", task.ClaimedAt)
	}
	if wantCompletedAt == nil {
		if task.CompletedAt != nil {
			t.Fatalf("CompletedAt = %v, want nil", task.CompletedAt)
		}
		return
	}
	if task.CompletedAt == nil {
		t.Fatalf("CompletedAt = nil, want %v", wantCompletedAt)
	}
	if !task.CompletedAt.Equal(*wantCompletedAt) {
		t.Fatalf("CompletedAt = %v, want %v", task.CompletedAt, wantCompletedAt)
	}
}

var _ storage.TaskLifecycleStore = nonBulkTaskLifecycleStore{}
