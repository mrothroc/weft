package runtimeinit_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/entityservice"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

const mutationPreconditionProcess = `process: {name: mutation-preconditions}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: blocked}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [blocked, in_progress]}
 - {from: in_progress, to: [completed]}
 - {from: blocked, to: [todo]}
preconditions:
 - transition: {from: claimed, to: blocked}
   check: release_in_progress
 - transition: {from: in_progress, to: completed}
   check: release_in_progress
`

func TestTaskMutationBoundPreconditions(t *testing.T) {
	for _, tc := range []struct {
		name          string
		target        model.TaskStatus
		ambient       bool
		companionData bool
		entity        bool
	}{
		{name: "apply_lifecycle", target: model.TaskStatusBlocked},
		{name: "apply_lifecycle_in_transaction", target: model.TaskStatusBlocked, ambient: true},
		{name: "batch", target: model.TaskStatusBlocked},
		{name: "batch_with_data", target: model.TaskStatusBlocked, companionData: true},
		{name: "batch_in_transaction", target: model.TaskStatusBlocked, ambient: true},
		{name: "batch_entity", target: model.TaskStatusBlocked, entity: true},
		{name: "complete", target: model.TaskStatusCompleted},
		{name: "complete_in_transaction", target: model.TaskStatusCompleted, ambient: true},
		{name: "complete_entity", target: model.TaskStatusCompleted, entity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, store, _, id, releaseID := newExecutionEntryFixture(t, mutationPreconditionProcess)
			svc := runtimeinit.NewRootTaskService(store, store.WorkflowProjectRoot(), false)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			setRelease := func(status string) {
				t.Helper()
				if _, err := store.UpdateRelease(ctx, releaseID, model.UpdateRelease{Status: &status}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.target == model.TaskStatusCompleted {
				setRelease("in_progress")
				if _, err := svc.TransitionTask(ctx, id, service.TaskTransitionCommand{Status: model.TaskStatusInProgress}); err != nil {
					t.Fatal(err)
				}
				setRelease("planned")
			}

			provider := entityservice.NewProviderFromStore(store)
			apply := func(force bool) error {
				if tc.entity {
					return applyEntityMutation(ctx, provider, id, releaseID, tc.target, force)
				}
				run := func(bound *service.TaskService) error {
					switch {
					case tc.target == model.TaskStatusCompleted:
						_, err := bound.Complete(ctx, id, "owner", "finished")
						return err
					case strings.HasPrefix(tc.name, "batch"):
						update := model.BatchTaskUpdate{Status: &tc.target}
						if tc.companionData {
							priority := "high"
							update.Priority = &priority
						}
						_, err := bound.BatchUpdate(ctx, model.BatchTaskFilter{ReleaseID: releaseID}, update, force)
						return err
					default:
						_, err := bound.ApplyTaskLifecycle(ctx, id, service.TaskLifecycleCommand{Status: &tc.target, Force: force})
						return err
					}
				}
				if tc.ambient {
					return store.WithTx(ctx, func(tx storage.Store) error { return run(svc.InTransaction(tx)) })
				}
				return run(svc)
			}

			before, err := store.GetTask(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			refusal := apply(false)
			after, err := store.GetTask(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			wantInvalid := model.ErrInvalid
			if tc.entity {
				wantInvalid = apperrors.ErrInvalid
			}
			if !errors.Is(refusal, wantInvalid) || !strings.Contains(refusal.Error(), `still in "planned"`) {
				t.Fatalf("want bound release precondition refusal, got %v (status %s)", refusal, after.Status)
			}
			if !after.UpdatedAt.Equal(before.UpdatedAt) || after.Status != before.Status || after.ClaimedBy != before.ClaimedBy || after.Priority != before.Priority {
				t.Fatal("refusal changed the task snapshot")
			}

			setRelease("in_progress")
			if err := apply(false); err != nil {
				t.Fatalf("bound precondition refused an active release: %v", err)
			}
			after, err = store.GetTask(ctx, id)
			if err != nil || after.Status != tc.target {
				t.Fatalf("admitted mutation did not reach %s: %v", tc.target, err)
			}
			if tc.companionData && after.Priority != "high" {
				t.Fatalf("companion update lost priority: %s", after.Priority)
			}

			setRelease("planned")
			if tc.target == model.TaskStatusCompleted {
				if err := apply(false); err != nil {
					t.Fatalf("completion retry re-evaluated the settled edge: %v", err)
				}
				return
			}
			if err := apply(false); err != nil {
				t.Fatalf("same-status mutation re-evaluated the settled edge: %v", err)
			}
			setRelease("in_progress")
			if _, err := svc.TransitionTask(ctx, id, service.TaskTransitionCommand{Status: model.TaskStatusClaimed, ClaimedBy: "owner", Force: true}); err != nil {
				t.Fatal(err)
			}
			setRelease("planned")
			if err := apply(true); err != nil {
				t.Fatalf("forced mutation evaluated the bound precondition: %v", err)
			}
		})
	}
}

func applyEntityMutation(ctx context.Context, provider *entityservice.Provider, id, releaseID string, target model.TaskStatus, force bool) error {
	if target == model.TaskStatusCompleted {
		_, err := provider.Transition(ctx, entity.LifecycleOp{
			Ref:     entity.Ref{Kind: entityservice.KindTask, ID: id},
			Stage:   entity.LifecycleStage(target),
			ActorID: "owner",
			Reason:  "finished",
		})
		return err
	}
	_, err := provider.BatchUpdate(ctx, entity.BatchUpdateOp{
		Kind: entityservice.KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "release_id", Op: entity.OpEqual, Value: releaseID},
		}},
		Data: map[string]any{"status": string(target), "_force": force},
	})
	return err
}
