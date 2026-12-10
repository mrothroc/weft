package pluginserver

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestTaskClaimAdapterRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tests := []struct {
		name                     string
		policy                   claimOwnerPolicy
		owner                    string
		preClaimedBy             string
		missingTask              bool
		wantErr                  bool
		wantErrIs                error
		wantStatus               model.TaskStatus
		wantClaimedBy            string
		wantUpdatedAtUnchanged   bool
		wantClaimedAtUnchanged   bool
		wantClaimedAtCleared     bool
		wantClaimedAtStillExists bool
	}{
		{
			name:                 "fixed owner releases its own claim",
			policy:               fixedOwner,
			owner:                "worker-fixed",
			preClaimedBy:         "worker-fixed",
			wantStatus:           model.TaskStatusTodo,
			wantClaimedBy:        "",
			wantClaimedAtCleared: true,
		},
		{
			name:                     "fixed owner rejects claim held by another agent",
			policy:                   fixedOwner,
			owner:                    "worker-fixed",
			preClaimedBy:             "other-agent",
			wantErr:                  true,
			wantErrIs:                model.ErrForbidden,
			wantStatus:               model.TaskStatusClaimed,
			wantClaimedBy:            "other-agent",
			wantClaimedAtUnchanged:   true,
			wantClaimedAtStillExists: true,
		},
		{
			name:                 "current owner releases claim held by another agent",
			policy:               currentOwner,
			owner:                "scheduler-agent",
			preClaimedBy:         "other-agent",
			wantStatus:           model.TaskStatusTodo,
			wantClaimedBy:        "",
			wantClaimedAtCleared: true,
		},
		{
			name:                   "unclaimed todo release is a no-op",
			policy:                 fixedOwner,
			owner:                  "worker-fixed",
			wantStatus:             model.TaskStatusTodo,
			wantClaimedBy:          "",
			wantUpdatedAtUnchanged: true,
			wantClaimedAtCleared:   true,
		},
		{
			name:        "missing task returns an error",
			policy:      currentOwner,
			owner:       "scheduler-agent",
			missingTask: true,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, store, projectID := newTaskClaimAdapterTestService(t)
			adapter := newTaskClaimAdapter(svc, tt.policy, tt.owner, "test released task")

			taskID := "missing-task"
			var before *model.Task
			if !tt.missingTask {
				task := createTaskClaimAdapterTestTask(t, ctx, svc, projectID, tt.name)
				taskID = task.ID
				if tt.preClaimedBy != "" {
					if _, err := svc.Claim(ctx, taskID, tt.preClaimedBy); err != nil {
						t.Fatalf("Claim fixture: %v", err)
					}
				}
				before = mustGetTaskClaimAdapterTestTask(t, ctx, store, taskID)
			}

			err := adapter.Release(ctx, taskID)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Release returned nil error, want error")
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("Release error = %v, want errors.Is(..., %v)", err, tt.wantErrIs)
				}
			} else if err != nil {
				t.Fatalf("Release: %v", err)
			}

			if tt.missingTask {
				return
			}

			after := mustGetTaskClaimAdapterTestTask(t, ctx, store, taskID)
			assertTaskClaimAdapterState(t, after, tt.wantStatus, tt.wantClaimedBy)
			if tt.wantUpdatedAtUnchanged && !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("UpdatedAt changed on no-op release: before=%s after=%s", before.UpdatedAt, after.UpdatedAt)
			}
			if tt.wantClaimedAtUnchanged && !taskClaimAdapterTimesEqual(after.ClaimedAt, before.ClaimedAt) {
				t.Fatalf("ClaimedAt changed on failed release: before=%v after=%v", before.ClaimedAt, after.ClaimedAt)
			}
			if tt.wantClaimedAtCleared && after.ClaimedAt != nil {
				t.Fatalf("ClaimedAt = %v, want nil", after.ClaimedAt)
			}
			if tt.wantClaimedAtStillExists && after.ClaimedAt == nil {
				t.Fatalf("ClaimedAt = nil, want existing claim timestamp")
			}
		})
	}
}

func TestTaskClaimAdapterMarkFailedForcesBlockAndClearsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, store, projectID := newTaskClaimAdapterTestService(t)
	task := createTaskClaimAdapterTestTask(t, ctx, svc, projectID, "forced failure")
	if _, err := svc.Claim(ctx, task.ID, "claim-owner"); err != nil {
		t.Fatalf("Claim fixture: %v", err)
	}

	adapter := newTaskClaimAdapter(svc, fixedOwner, "different-owner", "test released task")
	if err := adapter.MarkFailed(ctx, task.ID, "executor failed"); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}

	after := mustGetTaskClaimAdapterTestTask(t, ctx, store, task.ID)
	assertTaskClaimAdapterState(t, after, model.TaskStatusBlocked, "")
	if after.ClaimedAt != nil {
		t.Fatalf("ClaimedAt = %v, want nil", after.ClaimedAt)
	}
}

func TestTaskClaimAdapterClaimPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tests := []struct {
		name          string
		policy        claimOwnerPolicy
		owner         string
		callerAgentID string
		wantClaimedBy string
	}{
		{
			name:          "fixed owner ignores caller agent",
			policy:        fixedOwner,
			owner:         "worker-fixed",
			callerAgentID: "someone-else",
			wantClaimedBy: "worker-fixed",
		},
		{
			name:          "current owner uses explicit caller agent",
			policy:        currentOwner,
			owner:         "scheduler-agent",
			callerAgentID: "explicit-agent",
			wantClaimedBy: "explicit-agent",
		},
		{
			name:          "current owner falls back to adapter owner",
			policy:        currentOwner,
			owner:         "scheduler-agent",
			callerAgentID: "",
			wantClaimedBy: "scheduler-agent",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, store, projectID := newTaskClaimAdapterTestService(t)
			task := createTaskClaimAdapterTestTask(t, ctx, svc, projectID, tt.name)
			adapter := newTaskClaimAdapter(svc, tt.policy, tt.owner, "test released task")

			if err := adapter.Claim(ctx, task.ID, tt.callerAgentID); err != nil {
				t.Fatalf("Claim: %v", err)
			}

			after := mustGetTaskClaimAdapterTestTask(t, ctx, store, task.ID)
			assertTaskClaimAdapterState(t, after, model.TaskStatusClaimed, tt.wantClaimedBy)
			if after.ClaimedAt == nil {
				t.Fatalf("ClaimedAt = nil, want claim timestamp")
			}
		})
	}
}

func newTaskClaimAdapterTestService(t *testing.T) (*service.TaskService, *pluginsqlite.SQLiteStore, string) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	svc := service.NewTaskService(service.DepsFromFullStore(store))
	project, err := store.CreateProject(context.Background(), model.CreateProject{Name: "task claim adapter test project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return svc, store, project.ID
}

func createTaskClaimAdapterTestTask(t *testing.T, ctx context.Context, svc *service.TaskService, projectID, title string) *model.Task {
	t.Helper()
	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     title,
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}
	return task
}

func mustGetTaskClaimAdapterTestTask(t *testing.T, ctx context.Context, store *pluginsqlite.SQLiteStore, taskID string) *model.Task {
	t.Helper()
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask(%s): %v", taskID, err)
	}
	return task
}

func assertTaskClaimAdapterState(t *testing.T, task *model.Task, wantStatus model.TaskStatus, wantClaimedBy string) {
	t.Helper()
	if task.Status != wantStatus {
		t.Fatalf("Status = %q, want %q", task.Status, wantStatus)
	}
	if task.ClaimedBy != wantClaimedBy {
		t.Fatalf("ClaimedBy = %q, want %q", task.ClaimedBy, wantClaimedBy)
	}
}

func taskClaimAdapterTimesEqual(a, b *time.Time) bool {
	switch {
	case a == nil && b == nil:
		return true
	case a == nil || b == nil:
		return false
	default:
		return a.Equal(*b)
	}
}
