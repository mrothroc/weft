package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskLifecycleProgressWire(t *testing.T) {
	for _, name := range []string{"design_origin", "in_progress"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := b4HandlerStore(t)
			p := b4HandlerPlugin(t, store)
			project := liveProjectID(t, p)
			id := liveTaskID(t, p, project, "", "progress wire", name == "design_origin")
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "executor"})
			if got := b4HandlerGet(t, store, id).Status; got != model.TaskStatusClaimed {
				t.Fatalf("claim status=%s", got)
			}
			if name == "in_progress" {
				liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": id, "status": "in_progress", "agent_id": "executor"})
			}
			before := b4HandlerGet(t, store, id)
			history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			if name == "design_origin" {
				enteredDesign := false
				for _, row := range history {
					enteredDesign = enteredDesign || row.ToStatus == "needs_design"
				}
				if !enteredDesign {
					t.Fatal("production create did not record needs_design origin")
				}
			}
			if _, err := store.GetDesignByTaskID(ctx, id); !errors.Is(err, model.ErrNotFound) {
				t.Fatalf("unexpected design: %v", err)
			}
			reviews, err := store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range reviews {
				if row.ReviewType == model.ReviewTypeDesign && row.Verdict == model.ReviewVerdictApproved {
					t.Fatal("fixture already has approved design review")
				}
			}
			progress, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			work, err := store.ListWorkLogs(ctx, storage.WorkLogFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			for index, pct := range []int{10, 100} {
				notes := fmt.Sprintf("observed stage progress %d", pct)
				raw := liveCall(t, p, "tasks", map[string]any{"action": "log_progress", "task_id": id, "agent_id": "executor", "percentage": pct, "notes": notes})
				response := lifecycleResponseObject(t, raw)
				var status string
				if err := json.Unmarshal(response["status"], &status); err != nil || status != string(before.Status) {
					t.Fatalf("progress advanced wire status=%q, want %s (err=%v)", status, before.Status, err)
				}
				after := b4HandlerGet(t, store, id)
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("progress mutated lifecycle: before=%+v after=%+v", before, after)
				}
				getRaw := liveCall(t, p, "tasks", map[string]any{"action": "get", "id": id})
				var got struct {
					model.Task
					Name          string `json:"name"`
					AssignedAgent string `json:"assigned_agent"`
				}
				if err := json.Unmarshal(getRaw, &got); err != nil {
					t.Fatalf("decode tasks get snapshot: %v", err)
				}
				got.Title, got.AssignedTo = got.Name, got.AssignedAgent
				if !reflect.DeepEqual(before, &got.Task) {
					t.Fatalf("tasks get snapshot changed: %+v", got)
				}
				afterHistory, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
				if err != nil || !reflect.DeepEqual(history, afterHistory) {
					t.Fatalf("progress changed history: %v (err=%v)", afterHistory, err)
				}
				rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: id})
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, row := range rows {
					found = found || (row.Percentage == pct && row.Notes == notes)
				}
				if len(rows) != len(progress)+index+1 || !found {
					t.Fatalf("progress entry missing: percentage=%d notes=%q rows=%+v", pct, notes, rows)
				}
				logs, err := store.ListWorkLogs(ctx, storage.WorkLogFilter{TaskID: id})
				if err != nil {
					t.Fatal(err)
				}
				found = false
				for _, row := range logs {
					found = found || (row.EventType == model.WorkLogEventProgress && row.AgentName == "executor" && strings.Contains(row.Summary, notes))
				}
				if len(logs) != len(work)+index+1 || !found {
					t.Fatalf("progress work evidence missing: %+v", logs)
				}
			}
			if _, err := store.GetDesignByTaskID(ctx, id); !errors.Is(err, model.ErrNotFound) {
				t.Fatalf("progress fabricated design: %v", err)
			}
		})
	}
}

func TestTaskLifecycleProgressGuidanceWire(t *testing.T) {
	for _, pct := range []int{0, 50, 99, 100} {
		t.Run(fmt.Sprint(pct), func(t *testing.T) {
			p := newLiveGuidancePlugin(t)
			project := liveProjectID(t, p)
			id := liveTaskID(t, p, project, "", "delegated progress", false)
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "executor"})
			raw := liveCall(t, p, "tasks", map[string]any{"action": "log_progress", "task_id": id, "agent_id": "executor", "percentage": pct})
			response := lifecycleResponseObject(t, raw)
			object := lifecycleResponseObject(t, response["pattern_guidance"])
			if _, ok := object["required_actions"]; !ok {
				t.Fatal("missing required_actions wire key")
			}
			g := livePatternGuidance(t, raw)
			for _, action := range g.RequiredActions {
				parts := strings.Fields(action.Command)
				if len(parts) > 0 && parts[0] == "tasks" {
					for _, part := range parts[1:] {
						if part == "action=complete" {
							t.Fatalf("progress guidance requires complete: %s", action.Command)
						}
					}
				}
			}
			if len(g.RequiredActions) != 1 || g.TotalSteps != len(g.RequiredActions) || g.StepNumber != 1 || !g.NextStepRequired {
				t.Fatalf("invalid guidance steps: %+v", g)
			}
			action := g.RequiredActions[0]
			if pct < 100 {
				want := "tasks action=log_progress task_id=" + id + " agent_id=executor percentage=<progress>"
				if action.Command != want {
					t.Fatalf("progress command=%q, want %q", action.Command, want)
				}
			} else if action.Command != "" || action.Description != "Report readiness and acceptance evidence through your assignment's handoff procedure." {
				t.Fatalf("100%% handoff action=%+v", action)
			}
			for _, want := range []string{"does not advance", "coordinator", "worker", "solo"} {
				if !strings.Contains(g.Guidance, want) {
					t.Errorf("guidance missing %q: %s", want, g.Guidance)
				}
			}
			if strings.Contains(g.Guidance, "tasks action=complete") || strings.Contains(g.Guidance, "ready to complete") {
				t.Errorf("guidance tells claimant to complete: %s", g.Guidance)
			}
			if pct == 100 && !strings.Contains(g.Guidance, "does not establish design approval or task completion") {
				t.Errorf("percentage mistaken for approval: %s", g.Guidance)
			}
		})
	}
}
