package service

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestPluginTaskDesignClearHalfFilledPairRefused(t *testing.T) {
	for _, method := range []string{"Transition", "TransitionAndClearClaim"} {
		t.Run(method, func(t *testing.T) {
			for _, tc := range []struct{ name, actor, reason string }{
				{"actor-only", "operator", ""},
				{"reason-only", "", "handoff"},
				{"blank-actor", " \t", "handoff"},
				{"blank-reason", "operator", " \t"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					svc, store := newPluginTestTaskService(t)
					ctx := context.Background()
					task, err := svc.Create(ctx, model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "needs clear", NeedsDesign: true})
					if err != nil {
						t.Fatal(err)
					}
					before, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
					if err != nil {
						t.Fatal(err)
					}
					if method == "TransitionAndClearClaim" {
						_, err = svc.TransitionTaskAndClearClaim(ctx, task.ID, TaskClearClaimCommand{Status: model.TaskStatusTodo, Reason: "clear", DesignClear: &TaskDesignClear{Actor: tc.actor, Reason: tc.reason}})
					} else {
						_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "clear", DesignClear: &TaskDesignClear{Actor: tc.actor, Reason: tc.reason}})
					}
					if !errors.Is(err, model.ErrInvalid) {
						t.Fatalf("half-filled pair error = %v, want ErrInvalid", err)
					}
					after, err := store.GetTask(ctx, task.ID)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(task, after) {
						t.Errorf("refused clear mutated task: before=%#v after=%#v", task, after)
					}
					rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(before, rows) {
						t.Errorf("refused clear wrote history: before=%#v after=%#v", before, rows)
					}
				})
			}
		})
	}
}
