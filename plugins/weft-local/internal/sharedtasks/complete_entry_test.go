package sharedtasks_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func adapterCompletionExpected(id, state string) string {
	if state == "completed" {
		return fmt.Sprintf("task %s is already completed; read back with tasks get (and tasks list_status_history for the completion summary) before taking any further action: invalid argument", id)
	}
	if state == "todo" || state == "needs_design" || state == "ready_for_implementation" {
		return fmt.Sprintf("cannot complete task in status %q: claim it first (tasks claim with your agent_id), then complete with a non-blank summary; complete requires \"claimed\" or \"in_progress\": invalid argument", state)
	}
	return fmt.Sprintf("cannot complete task in status %q: complete requires \"claimed\" or \"in_progress\"; read back with tasks get before retrying: invalid argument", state)
}

func TestSharedCompleteEntryContract(t *testing.T) {
	for _, state := range append(model.TaskStatuses(), "unknown") {
		name := state
		if state == "completed" {
			name = "already_completed"
		}
		t.Run(name, func(t *testing.T) {
			svc, store := newTestServiceForAdapter(t)
			task := seedClaimableTask(t, svc, store)
			h := sharedtasks.New(fromCollaborators(svc.SharedHandlerCollaborators()))
			if state == "claimed" || state == "in_progress" {
				if _, err := h.Claim(t.Context(), task.ID, shared.Actor{AgentID: "owner"}); err != nil {
					t.Fatal(err)
				}
				if state == "in_progress" {
					if _, err := svc.TransitionTask(t.Context(), task.ID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ChangedBy: "owner", Reason: "working"}); err != nil {
						t.Fatal(err)
					}
				}
			} else if state == "completed" {
				if _, err := svc.Claim(t.Context(), task.ID, "owner"); err != nil {
					t.Fatal(err)
				}
				enterAdapterCheckedWork(t, svc, task.ID)
				if _, err := svc.Complete(t.Context(), task.ID, "owner", "earlier completion"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := store.DB().Exec("UPDATE tasks SET status=? WHERE id=?", state, task.ID); err != nil {
				t.Fatal(err)
			}
			before, err := svc.Get(t.Context(), task.ID)
			if err != nil {
				t.Fatal(err)
			}
			filter := storage.StatusLogFilter{TaskID: task.ID}
			rows, err := svc.ListStatusTransitions(t.Context(), filter)
			if err != nil {
				t.Fatal(err)
			}
			result, err := h.Complete(t.Context(), task.ID, "  finished work  ", shared.Actor{AgentID: "owner"})
			after, readErr := svc.Get(t.Context(), task.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			history, readErr := svc.ListStatusTransitions(t.Context(), filter)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if state == "in_progress" {
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusCompleted || after.ClaimedBy != "" || after.AssignedTo != "" || after.ClaimedAt != nil || after.CompletedAt == nil {
					t.Fatalf("completion = %+v", after)
				}
				count := 0
				for _, row := range history {
					if row.ToStatus == "completed" {
						count++
						if row.Reason != "  finished work  " || row.ChangedBy != "owner" {
							t.Errorf("history = %+v", row)
						}
					}
				}
				if len(history) != len(rows)+1 || count != 1 {
					t.Error("completion history must be recorded exactly once")
				}
				return
			}
			expected := adapterCompletionExpected(task.ID, state)
			if state == "claimed" {
				expected = "invalid argument: task " + task.ID + " must move to in_progress (or the workflow's work state) after claiming before completing"
			}
			if result != nil || !errors.Is(err, shared.ErrInvalid) || err.Error() != expected {
				t.Errorf("refusal = %v", err)
			}
			if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(rows, history) {
				t.Error("refusal mutated task/history")
			}
		})
	}
	t.Run("missing_summary", func(t *testing.T) {
		for _, summary := range []string{"", " \t\n", "\u2003"} {
			t.Run(fmt.Sprintf("%q", summary), func(t *testing.T) {
				svc, store := newTestServiceForAdapter(t)
				task := seedClaimableTask(t, svc, store)
				h := sharedtasks.New(fromCollaborators(svc.SharedHandlerCollaborators()))
				if _, err := h.Claim(t.Context(), task.ID, shared.Actor{AgentID: "owner"}); err != nil {
					t.Fatal(err)
				}
				before, err := svc.Get(t.Context(), task.ID)
				if err != nil {
					t.Fatal(err)
				}
				result, err := h.Complete(t.Context(), task.ID, summary, shared.Actor{AgentID: "owner"})
				if result != nil || !errors.Is(err, shared.ErrInvalid) || err.Error() != "summary is required: invalid argument" {
					t.Errorf("summary refusal = %v", err)
				}
				after, err := svc.Get(t.Context(), task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Error("missing summary mutated task")
				}
			})
		}
	})
}
