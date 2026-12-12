package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestPluginTaskDesignClearAuditFailureRollsBack(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "rollback clear",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	svc := NewTaskService(DepsFromFullStore(&failStatusTransitionStore{SQLiteStore: store}))
	_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "not required", DesignClear: &TaskDesignClear{Actor: "alice", Reason: "no design needed"}})
	if err == nil {
		t.Fatal("Transition with failing audit should error")
	}
	if !strings.Contains(err.Error(), "rolled back to needs_design") {
		t.Fatalf("Transition error = %v, want rollback message", err)
	}

	got, err := baseSvc.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("Get after rollback: %v", err)
	}
	if got.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("Status after rollback = %q, want needs_design", got.Status)
	}
}

func TestPluginTaskDesignClearToClaimedRejected(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "clear must land todo",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	for _, tc := range []struct {
		name              string
		claimant          string
		force             bool
		clear             TaskDesignClear
		wantClaimGuidance bool
		wantClearGuidance bool
	}{
		{name: "missing_claimant", clear: TaskDesignClear{Actor: " alice ", Reason: " no design needed "}, wantClaimGuidance: true, wantClearGuidance: true},
		{name: "explicit_claimant", claimant: "agent-alpha", clear: TaskDesignClear{Actor: "alice", Reason: "no design needed"}, wantClearGuidance: true},
		{name: "incomplete_pair", clear: TaskDesignClear{Actor: "alice", Reason: " "}, wantClaimGuidance: true},
		{name: "forced", force: true, clear: TaskDesignClear{Actor: "alice", Reason: "no design needed"}, wantClaimGuidance: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := svc.Get(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			filter := storage.StatusLogFilter{TaskID: task.ID}
			history, err := store.ListStatusTransitions(ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{
				Status: model.TaskStatusClaimed, ClaimedBy: tc.claimant, Force: tc.force,
				Reason: "not required", DesignClear: &tc.clear,
			})
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("transition claimed with design clear error = %v, want ErrInvalid", err)
			}
			if got := strings.Contains(err.Error(), "claim first"); got != tc.wantClaimGuidance {
				t.Errorf("transition error = %q, want claim-first guidance present = %t", err, tc.wantClaimGuidance)
			}
			if got := strings.Contains(err.Error(), "returns the task to todo"); got != tc.wantClearGuidance {
				t.Errorf("transition error = %q, want return-to-todo guidance present = %t", err, tc.wantClearGuidance)
			}
			after, err := svc.Get(ctx, task.ID)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("refusal changed task: before=%+v after=%+v err=%v", before, after, err)
			}
			rows, err := store.ListStatusTransitions(ctx, filter)
			if err != nil || !reflect.DeepEqual(rows, history) {
				t.Fatalf("refusal changed history: before=%+v after=%+v err=%v", history, rows, err)
			}
		})
	}
}
