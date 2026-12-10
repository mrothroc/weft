package service

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func TestTaskLifecycleCompletedExitClearsCompletedAt(t *testing.T) {
	cases := []struct {
		name   string
		target model.TaskStatus
	}{
		{name: "completed_to_todo", target: model.TaskStatusTodo},
		{name: "completed_to_blocked", target: model.TaskStatusBlocked},
		{name: "completed_to_escalated", target: model.TaskStatusEscalated},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			projectID := createProjectForPluginTasks(t, store)
			ctx := context.Background()
			const agent = "completed-exit-agent"

			task, err := svc.Create(ctx, model.CreateTask{
				ProjectID:   projectID,
				Title:       "completed exit clears completed_at",
				NeedsDesign: false,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := svc.Claim(ctx, task.ID, agent); err != nil {
				t.Fatalf("Claim: %v", err)
			}
			enterCheckedWorkForTest(t, svc, task.ID)
			completed, err := svc.Complete(ctx, task.ID, agent, "done")
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if completed.CompletedAt == nil {
				t.Fatal("completed task CompletedAt = nil, want non-nil")
			}

			if _, err := svc.TransitionTaskAndClearClaim(ctx, task.ID, TaskClearClaimCommand{Status: tc.target, Reason: "force completed exit", Force: true}); err != nil {
				t.Fatalf("TransitionAndClearClaim(%s): %v", tc.target, err)
			}
			got, err := svc.Get(ctx, task.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.Status != tc.target {
				t.Fatalf("status = %q, want %q", got.Status, tc.target)
			}
			if got.CompletedAt != nil {
				t.Fatalf("CompletedAt = %v, want nil", got.CompletedAt)
			}
		})
	}
}

func TestTaskLifecycleReleaseFromCompletedClearsCompletedAt(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()
	const agent = "completed-release-agent"

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "completed release clears completed_at",
		NeedsDesign: false,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, agent); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	completed, err := svc.Complete(ctx, task.ID, agent, "done")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if completed.CompletedAt == nil {
		t.Fatal("completed task CompletedAt = nil, want non-nil")
	}

	released, err := svc.Release(ctx, task.ID, taskpolicy.CoordinatorAgentID, "coordinator completed release")
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Fatalf("status = %q, want %q", released.Status, model.TaskStatusTodo)
	}
	if released.CompletedAt != nil {
		t.Fatalf("CompletedAt = %v, want nil", released.CompletedAt)
	}
}
