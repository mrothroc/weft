package sqlite

import (
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDispatchTaskOwnerExcludesCompetingWriters(t *testing.T) {
	for _, route := range []string{"root_transition", "tx_transition", "claim", "lock", "combined", "scheduler"} {
		t.Run(route, func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			seedDispatchTaskOwner(t, s, task.ID)
			var err error
			switch route {
			case "root_transition":
				_, err = s.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusCancelled))
			case "tx_transition":
				err = s.WithTx(t.Context(), func(tx storage.Store) error {
					_, e := tx.(storage.TaskLifecycleStore).UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusCancelled))
					return e
				})
			case "claim":
				_, err = s.ClaimTaskLifecycle(t.Context(), task.ID, "other", &task.UpdatedAt)
			case "lock":
				lock := "other"
				_, err = s.UpdateTask(t.Context(), task.ID, model.UpdateTaskData{LockedBy: &lock, ExpectedUpdatedAt: &task.UpdatedAt})
			case "combined":
				title := "must roll back"
				err = s.WithTx(t.Context(), func(tx storage.Store) error {
					_, e := tx.(storage.TaskDataLifecycleStore).UpdateTaskDataAndLifecycle(t.Context(), task.ID, model.UpdateTaskData{Title: &title}, sessionPatch(task, model.TaskStatusCancelled))
					return e
				})
			case "scheduler":
				err = s.WithTx(t.Context(), func(tx storage.Store) error {
					held, e := SchedulerExecutionHeld(t.Context(), tx, task.ID)
					if e == nil && !held {
						t.Error("scheduler missed dispatch task owner")
					}
					return e
				})
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, model.ErrConflict) {
				t.Fatalf("%s stole lifecycle owner: %v", route, err)
			}
			current, e := s.GetTask(t.Context(), task.ID)
			if e != nil || current.Status != task.Status || current.Title != task.Title || current.LockedBy != "" || !current.UpdatedAt.Equal(task.UpdatedAt) {
				t.Fatalf("refused mutation changed task: %v", e)
			}
		})
	}
}
func TestDispatchTaskOwnerAllowsVersionedDataOnlyUpdate(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	seedDispatchTaskOwner(t, s, task.ID)
	title := "updated data"
	updated, err := s.UpdateTask(t.Context(), task.ID, model.UpdateTaskData{Title: &title, ExpectedUpdatedAt: &task.UpdatedAt})
	if err != nil || updated.Title != title {
		t.Fatalf("owner blocked data-only OCC: %v", err)
	}
}
