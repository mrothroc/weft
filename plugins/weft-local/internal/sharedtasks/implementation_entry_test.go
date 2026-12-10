package sharedtasks_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

type dependencyResolutionPublisher struct{ calls int }

func (p *dependencyResolutionPublisher) PublishResolution(context.Context, shared.ResolutionEvent) error {
	p.calls++
	return nil
}

func TestSharedDependencyEntry(t *testing.T) {
	for _, path := range []string{"reopen"} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			svc, store := newTestServiceForAdapter(t)
			row := seedClaimableTask(t, svc, store)
			row, err := svc.Claim(ctx, row.ID, "owner")
			if err != nil {
				t.Fatal(err)
			}
			blocker, err := svc.Create(ctx, model.CreateTask{ProjectID: row.ProjectID, Title: "prerequisite"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: row.ID, DependsOnTaskID: blocker.ID}); err != nil {
				t.Fatal(err)
			}
			h := sharedtasks.New(fromCollaborators(svc.SharedHandlerCollaborators()))
			sink := &auditResolutionSink{row: shared.Resolution{ID: "resolution", TaskID: row.ID}}
			pub := &dependencyResolutionPublisher{}
			h.Escalations, h.Publisher = sink, pub
			start := func() error {
				result, err := h.ResolveEscalation(ctx, "resolution", "continue", shared.Actor{AgentID: "owner"})
				if err != nil {
					return err
				}
				if sink.row.Status != "resolved" {
					t.Fatal("answer did not persist")
				}
				return result.ReopenError
			}
			t.Run("blocked", func(t *testing.T) {
				err := start()
				if !errors.Is(err, shared.ErrInvalid) || !strings.Contains(err.Error(), blocker.ID) {
					t.Errorf("shared entry must refuse naming blocker: %v", err)
				}
				after, err := store.GetTask(ctx, row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(after, row) {
					t.Error("shared refusal mutated task")
				}
				if pub.calls != 0 {
					t.Error("blocked reopen published resume")
				}
			})
			claimed := model.TaskStatusClaimed
			if _, err := svc.ApplyTaskLifecycle(ctx, row.ID, pluginservice.TaskLifecycleCommand{Status: &claimed, Force: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Claim(ctx, blocker.ID, "fixture"); err != nil {
				t.Fatal(err)
			}
			enterAdapterCheckedWork(t, svc, blocker.ID)
			if _, err := svc.TransitionTask(ctx, blocker.ID, pluginservice.TaskTransitionCommand{Status: model.TaskStatusCompleted, Force: true}); err != nil {
				t.Fatal(err)
			}
			t.Run("completed", func(t *testing.T) {
				if err := start(); err != nil {
					t.Fatal(err)
				}
				after, err := store.GetTask(ctx, row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusInProgress {
					t.Fatalf("shared entry=%s", after.Status)
				}
			})
		})
	}
}

func TestSharedDependencyDesignPrecedence(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestServiceForAdapter(t)
	row := seedClaimableTask(t, svc, store)
	status := model.TaskStatusNeedsDesign
	if _, err := svc.ApplyTaskLifecycle(ctx, row.ID, pluginservice.TaskLifecycleCommand{Status: &status, Force: true}); err != nil {
		t.Fatal(err)
	}
	blocker, err := svc.Create(ctx, model.CreateTask{ProjectID: row.ProjectID, Title: "prerequisite"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: row.ID, DependsOnTaskID: blocker.ID}); err != nil {
		t.Fatal(err)
	}
	h := sharedtasks.New(fromCollaborators(svc.SharedHandlerCollaborators()))
	h.Escalations = &auditResolutionSink{row: shared.Resolution{ID: "resolution", TaskID: row.ID}}
	result, err := h.ResolveEscalation(ctx, "resolution", "continue", shared.Actor{AgentID: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ReopenError == nil {
		t.Fatal("design start admitted")
	}
	msg := result.ReopenError.Error()
	if !strings.Contains(msg, "design requirement") || strings.Index(msg, blocker.ID) <= strings.Index(msg, "needs_design") {
		t.Fatalf("design refusal must precede blocker IDs: %s", msg)
	}
}
