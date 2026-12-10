package weftlocal

import (
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskCompleteToolContract(t *testing.T) {
	for _, state := range append(model.TaskStatuses(), "unknown") {
		name := state
		if state == "completed" {
			name = "already_completed"
		}
		t.Run(name, func(t *testing.T) {
			store := b4HandlerStore(t)
			p := b4HandlerPlugin(t, store)
			project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "completion"})
			if err != nil {
				t.Fatal(err)
			}
			svc := p.services.entity.Tasks
			task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "completion"})
			if err != nil {
				t.Fatal(err)
			}
			if state == "claimed" || state == "in_progress" {
				if _, err := svc.Claim(t.Context(), task.ID, "owner"); err != nil {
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
				enterPluginCheckedWork(t, p, task.ID)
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
			history, err := svc.ListStatusTransitions(t.Context(), filter)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "complete", "task_id": task.ID, "agent_id": "owner", "summary": "  finished work  "}))
			after, readErr := svc.Get(t.Context(), task.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			rows, readErr := svc.ListStatusTransitions(t.Context(), filter)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if state == "in_progress" {
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusCompleted || after.ClaimedBy != "" || after.ClaimedAt != nil || after.CompletedAt == nil || after.AssignedTo != before.AssignedTo {
					t.Fatalf("completion = %+v", after)
				}
				completions := 0
				for _, row := range rows {
					if row.ToStatus == "completed" {
						completions++
						if row.Reason != "  finished work  " || row.ChangedBy != "owner" {
							t.Errorf("history = %+v", row)
						}
					}
				}
				if len(rows) != len(history)+1 || completions != 1 {
					t.Fatal("completion history not recorded exactly once")
				}
				return
			}
			switch state {
			case "claimed":
				var refusal *ProtocolError
				if len(raw) != 0 || !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || refusal.Details["error_kind"] != "release_check_required" {
					t.Fatalf("unchecked claimed completion: %v", err)
				}
			case "completed":
				if err != nil {
					t.Fatalf("same-terminal retry=%v", err)
				}
			default:
				var pe *ProtocolError
				reason := "invalid_completion_source"
				if state == "unknown" {
					reason = "unknown_completion_source"
				}
				if state == "cancelled" {
					reason = "no_legal_success_terminal"
				}
				if len(raw) != 0 || !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Details["reason"] != reason || pe.Details["process_name"] != "software-engineering" {
					t.Errorf("typed refusal=%v want %s", err, reason)
				}
			}
			if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(history, rows) {
				t.Error("refusal mutated task/history")
			}
		})
	}
	t.Run("missing_summary", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			value any
			omit  bool
		}{
			{"absent", nil, true}, {"null", nil, false}, {"empty", "", false}, {"ascii", " \t\n", false}, {"unicode", "\u2003", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := b4HandlerStore(t)
				p := b4HandlerPlugin(t, store)
				project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "summary"})
				if err != nil {
					t.Fatal(err)
				}
				svc := p.services.entity.Tasks
				task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "summary"})
				if err != nil {
					t.Fatal(err)
				}
				before, err := svc.Claim(t.Context(), task.ID, "owner")
				if err != nil {
					t.Fatal(err)
				}
				args := map[string]any{"action": "complete", "task_id": task.ID, "agent_id": "owner"}
				if !tc.omit {
					args["summary"] = tc.value
				}
				_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
				var pe *ProtocolError
				if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Message != "missing required field: summary" {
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
