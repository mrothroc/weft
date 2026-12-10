package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func TestCompleteDelegation_LegacyBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, actor, summary string
		locked               bool
		wantErr              error
	}{
		{"owner", "owner", "done", false, nil},
		{"empty_summary", "owner", "", false, nil},
		{"locked_owner", "owner", "done", true, nil},
		{"stranger", "stranger", "done", false, model.ErrForbidden},
		{"coordinator", taskpolicy.CoordinatorAgentID, "done", false, model.ErrForbidden},
		{"empty_actor", "", "done", false, model.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			ctx := context.Background()
			task, err := svc.Create(ctx, model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "full task", Description: "retain body"})
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := svc.Claim(ctx, task.ID, "owner")
			if err != nil {
				t.Fatal(err)
			}
			if tc.locked {
				lock := "different-runtime"
				if _, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{LockedBy: &lock, ExpectedUpdatedAt: &claimed.UpdatedAt}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.wantErr == nil {
				enterCheckedWorkForTest(t, svc, task.ID)
			}
			got, err := svc.Complete(ctx, task.ID, tc.actor, tc.summary)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Complete = %v, want %v", err, tc.wantErr)
				}
				after, err := svc.Get(ctx, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusClaimed || after.ClaimedBy != "owner" {
					t.Fatalf("refusal changed task: %+v", after)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.TaskStatusCompleted || got.AssignedTo != "owner" ||
				got.ClaimedBy != "" || got.ClaimedAt != nil || got.CompletedAt == nil ||
				got.Description != "retain body" || got.Title != task.Title {
				t.Fatalf("completion lost local lifecycle/body fields: %+v", got)
			}
		})
	}
}

func TestCompleteDelegation_ReadAndStatusBeforeOwnership(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	ctx := context.Background()
	if _, err := svc.Complete(ctx, "", "", ""); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("missing task = %v, want ErrNotFound", err)
	}
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "unclaimed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Complete(ctx, task.ID, "stranger", ""); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("unclaimed task = %v, want ErrInvalid", err)
	}
}
