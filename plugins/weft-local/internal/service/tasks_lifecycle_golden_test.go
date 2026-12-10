package service

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestPluginTaskLifecycleGolden_ClaimProgressCompleteAuditTrail(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()
	const agent = "golden-agent"

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "golden claim progress complete",
		NeedsDesign: false,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, agent); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	if _, err := svc.LogProgress(ctx, task.ID, agent, 50, "halfway"); err != nil {
		t.Fatalf("LogProgress: %v", err)
	}
	completed, err := svc.Complete(ctx, task.ID, agent, "done summary")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	assertTaskStatusTransitions(t, ctx, store, task.ID, []wantTaskStatusTransition{
		{from: model.TaskStatusTodo, to: model.TaskStatusClaimed, changedBy: agent, reason: "task claimed"},
		{from: model.TaskStatusClaimed, to: model.TaskStatusInProgress, changedBy: model.SystemAgentID, reason: "begin checked work"},
		{from: model.TaskStatusInProgress, to: model.TaskStatusCompleted, changedBy: agent, reason: "done summary"},
	})
	assertTaskWorkLogs(t, ctx, store, task.ID, []wantTaskWorkLog{
		{eventType: model.WorkLogEventClaim, agentName: agent, summary: "task claimed by golden-agent"},
		{eventType: model.WorkLogEventProgress, agentName: agent, summary: "50% complete: halfway"},
		{eventType: model.WorkLogEventComplete, agentName: agent, summary: "done summary"},
	})

	if completed.Status != model.TaskStatusCompleted {
		t.Fatalf("final status = %q, want %q", completed.Status, model.TaskStatusCompleted)
	}
	if completed.ClaimedBy != "" {
		t.Fatalf("final claimed_by = %q, want empty", completed.ClaimedBy)
	}
	if completed.ClaimedAt != nil {
		t.Fatalf("final claimed_at = %v, want nil", completed.ClaimedAt)
	}
	if completed.CompletedAt == nil {
		t.Fatal("final completed_at = nil, want non-nil")
	}
}

func TestPluginTaskLifecycleGolden_ClaimReleaseAuditTrail(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()
	const agent = "golden-agent"

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "golden claim release",
		NeedsDesign: false,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, agent); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	released, err := svc.Release(ctx, task.ID, agent, "stepping away")
	if err != nil {
		t.Fatalf("Release: %v", err)
	}

	assertTaskStatusTransitions(t, ctx, store, task.ID, []wantTaskStatusTransition{
		{from: model.TaskStatusTodo, to: model.TaskStatusClaimed, changedBy: agent, reason: "task claimed"},
		{from: model.TaskStatusClaimed, to: model.TaskStatusTodo, changedBy: agent, reason: "stepping away"},
	})
	assertTaskWorkLogs(t, ctx, store, task.ID, []wantTaskWorkLog{
		{eventType: model.WorkLogEventClaim, agentName: agent, summary: "task claimed by golden-agent"},
		{eventType: model.WorkLogEventRelease, agentName: agent, summary: "stepping away"},
	})

	if released.Status != model.TaskStatusTodo {
		t.Fatalf("final status = %q, want %q", released.Status, model.TaskStatusTodo)
	}
	if released.ClaimedBy != "" {
		t.Fatalf("final claimed_by = %q, want empty", released.ClaimedBy)
	}
	if released.ClaimedAt != nil {
		t.Fatalf("final claimed_at = %v, want nil", released.ClaimedAt)
	}
}

type wantTaskStatusTransition struct {
	from      model.TaskStatus
	to        model.TaskStatus
	changedBy string
	reason    string
}

func assertTaskStatusTransitions(t *testing.T, ctx context.Context, store interface {
	ListStatusTransitions(context.Context, storage.StatusLogFilter) ([]model.StatusTransition, error)
}, taskID string, want []wantTaskStatusTransition) {
	t.Helper()

	got, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("status transition count = %d, want %d: %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].FromStatus != string(want[i].from) {
			t.Fatalf("transition[%d].FromStatus = %q, want %q", i, got[i].FromStatus, want[i].from)
		}
		if got[i].ToStatus != string(want[i].to) {
			t.Fatalf("transition[%d].ToStatus = %q, want %q", i, got[i].ToStatus, want[i].to)
		}
		if got[i].ChangedBy != want[i].changedBy {
			t.Fatalf("transition[%d].ChangedBy = %q, want %q", i, got[i].ChangedBy, want[i].changedBy)
		}
		if got[i].Reason != want[i].reason {
			t.Fatalf("transition[%d].Reason = %q, want %q", i, got[i].Reason, want[i].reason)
		}
	}
}

type wantTaskWorkLog struct {
	eventType string
	agentName string
	summary   string
}

func assertTaskWorkLogs(t *testing.T, ctx context.Context, store interface {
	ListWorkLogs(context.Context, storage.WorkLogFilter) ([]model.WorkLog, error)
}, taskID string, want []wantTaskWorkLog) {
	t.Helper()

	got, err := store.ListWorkLogs(ctx, storage.WorkLogFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("ListWorkLogs: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("work log count = %d, want %d: %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].EventType != want[i].eventType {
			t.Fatalf("workLog[%d].EventType = %q, want %q", i, got[i].EventType, want[i].eventType)
		}
		if got[i].AgentName != want[i].agentName {
			t.Fatalf("workLog[%d].AgentName = %q, want %q", i, got[i].AgentName, want[i].agentName)
		}
		if got[i].Summary != want[i].summary {
			t.Fatalf("workLog[%d].Summary = %q, want %q", i, got[i].Summary, want[i].summary)
		}
	}
}
