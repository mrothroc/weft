package weftlocal

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/sdlc-contract/taskrelease"
)

func TestReleaseAdditionAdmission(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Release addition"}))
	active, err := p.Store().CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "Active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"create", "update", "batch"} {
		t.Run(action, func(t *testing.T) {
			args := map[string]any{"action": action, "release_id": active.ID}
			want := "release_addition_approval_required"
			var id string
			switch action {
			case "create":
				args["name"], args["project_id"] = "Refused create", project
			case "update":
				id = liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "name": "Before"}))
				args["task_id"], args["name"] = id, "Refused update"
			case "batch":
				id = liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "name": "Before"}))
				delete(args, "release_id")
				args["filter"] = map[string]any{"project_id": project}
				args["update_fields"] = map[string]any{"release_id": active.ID, "status": "cancelled"}
				args["force"] = true
				want = "release_addition_requires_task_command"
			}
			_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args))
			var refusal *ProtocolError
			if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" ||
				refusal.Details["error_kind"] != want || !strings.Contains(refusal.Message, "release_addition_approved_by") ||
				!strings.Contains(refusal.Message, "release_addition_reason") {
				t.Errorf("%s admitted or missing typed remedy, got %v", action, err)
			}
			rows, err := p.Store().ListTasks(ctx, storage.TaskFilter{ReleaseID: active.ID})
			if err != nil || len(rows) != 0 {
				t.Errorf("refused %s wrote membership: %v, %v", action, rows, err)
			}
			if id != "" {
				task, err := p.Store().GetTask(ctx, id)
				if err != nil || task.ReleaseID != "" || task.Title != "Before" || task.Status != model.TaskStatusTodo {
					t.Errorf("refused %s changed task: %+v, %v", action, task, err)
				}
				history, err := p.Store().ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
				if err != nil || len(history) != 0 {
					t.Errorf("refused %s wrote history: %v, %v", action, history, err)
				}
			}
		})
		// Each phase uses a fresh destination so the red test reports its own write.
		active, err = p.Store().CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "Active after " + action, Status: "in_progress"})
		if err != nil {
			t.Fatal(err)
		}
	}
}

type localTaskReleaseConformance struct{}

func (localTaskReleaseConformance) Observe(ct taskrelease.ConformanceT, scenario taskrelease.Scenario) taskrelease.Observation {
	t := ct.(*testing.T)
	t.Helper()
	p := testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": scenario.Name}))
	releaseInput := model.CreateRelease{ProjectID: project, Name: "Destination", Status: scenario.ReleaseStatus}
	if scenario.BacklogLabel {
		releaseInput.Labels = []string{"phase:backlog"}
	}
	release, err := p.Store().CreateRelease(ctx, releaseInput)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"action": scenario.Operation, "name": "After"}
	if !scenario.OmitDestination {
		if scenario.Operation == "update" {
			args["update_fields"] = map[string]any{"release_id": release.ID}
		} else {
			args["release_id"] = release.ID
		}
	}
	if scenario.ApprovedBy != nil {
		args["release_addition_approved_by"] = *scenario.ApprovedBy
	}
	if scenario.Reason != nil {
		args["release_addition_reason"] = *scenario.Reason
	}
	var before *model.Task
	var id, previous string
	if scenario.Operation == "update" {
		seed := model.CreateTask{ProjectID: project, Title: "Before"}
		if scenario.ExistingMember {
			seed.ReleaseID = release.ID
		}
		if scenario.FromOtherRelease {
			origin, err := p.Store().CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "Origin"})
			if err != nil {
				t.Fatal(err)
			}
			seed.ReleaseID = origin.ID
		}
		previous = seed.ReleaseID
		before, err = p.Store().CreateTask(ctx, seed)
		if err != nil {
			t.Fatal(err)
		}
		id = before.ID
		args["task_id"] = id
	} else {
		args["project_id"] = project
	}
	response, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args))
	var got taskrelease.Observation
	if err != nil {
		var refusal *ProtocolError
		if !errors.As(err, &refusal) {
			t.Fatal(err)
		}
		got.ErrorCode, got.ErrorMessage = refusal.Code, refusal.Message
		got.ErrorKind, _ = refusal.Details["error_kind"].(string)
	} else if id == "" {
		id = liveID(t, response)
	}
	if id == "" {
		rows, err := p.Store().ListTasks(ctx, storage.TaskFilter{ProjectID: project})
		if err != nil {
			t.Fatal(err)
		}
		got.Unchanged = len(rows) == 0
		return got
	}
	task, err := p.Store().GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	got.IsMember = task.ReleaseID == release.ID
	got.Unchanged = before != nil && task.UpdatedAt.Equal(before.UpdatedAt) &&
		task.ReleaseID == before.ReleaseID && task.Status == before.Status && task.Title == before.Title
	raw := liveCall(t, p, "tasks", map[string]any{"action": "list_status_history", "task_id": id})
	var history statusHistoryResponse[statusHistoryEntry]
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	for _, row := range history.History {
		if row.EventKind == "" {
			continue
		}
		got.Approvals = append(got.Approvals, taskrelease.Approval{
			Operation: row.Operation, ApprovedBy: row.ReleaseAdditionApprovedBy, Reason: row.ReleaseAdditionReason,
			EventKind: row.EventKind, TaskMatches: row.TaskID == id, ReleaseMatches: row.ReleaseID == release.ID,
			PreviousReleaseMatches: row.FromReleaseID != nil && *row.FromReleaseID == previous,
			StatusUnchanged:        row.OldStatus == row.NewStatus,
		})
	}
	return got
}

func TestTaskReleaseConformance(t *testing.T) {
	taskrelease.RunConformance(t, localTaskReleaseConformance{})
}

func TestReleaseAdditionHistoryAndRollback(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	store := p.Store().(*sqlite.SQLiteStore)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Release history"})
	if err != nil {
		t.Fatal(err)
	}
	active, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "Live", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "Before"})
	if err != nil {
		t.Fatal(err)
	}
	create := map[string]any{"action": "create", "project_id": project.ID, "name": "New", "needs_design": true, "release_id": active.ID,
		"release_addition_approved_by": "operator", "release_addition_reason": "explicit approval"}
	update := map[string]any{"action": "update", "task_id": before.ID, "name": "Changed", "status": "cancelled", "force": true,
		"release_id": active.ID, "release_addition_approved_by": "operator", "release_addition_reason": "explicit approval",
		"agent_id": "editor", "reason": "ordinary transition reason"}
	if _, err := store.DB().ExecContext(ctx, `CREATE TRIGGER refuse_approval BEFORE INSERT ON task_status_log
		WHEN json_extract(NEW.action_audit, '$.event') = 'release_addition_approved' BEGIN SELECT RAISE(FAIL, 'approval audit refused'); END`); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{create, update} {
		if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args)); err == nil {
			t.Fatalf("%s succeeded despite mandatory history failure", args["action"])
		}
	}
	remaining, err := store.ListTasks(ctx, storage.TaskFilter{ProjectID: project.ID})
	if err != nil || len(remaining) != 1 || remaining[0].ID != before.ID || remaining[0].Title != before.Title ||
		remaining[0].ReleaseID != "" || remaining[0].Status != before.Status || !remaining[0].UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("rollback left tasks %+v, %v", remaining, err)
	}
	history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{IncludeApprovalEvents: true})
	if err != nil || len(history) != 0 {
		t.Fatalf("rollback left history %+v, %v", history, err)
	}
	if _, err := store.DB().ExecContext(ctx, "DROP TRIGGER refuse_approval"); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{create, update} {
		raw := liveCall(t, p, "tasks", args)
		id := liveID(t, raw)
		row, err := store.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id, IncludeApprovalEvents: true, Descending: true})
		if err != nil || len(history) != 2 {
			t.Fatalf("history = %+v, %v", history, err)
		}
		event, lifecycle := history[0], history[1]
		if event.ActionAudit == nil || event.ActionAudit.Event != "release_addition_approved" ||
			event.ActionAudit.ReleaseAddition == nil || event.ActionAudit.ReleaseAddition.FromReleaseID != "" ||
			event.ActionAudit.ReleaseAddition.ReleaseID != active.ID || event.ChangedBy != "operator" ||
			event.Reason != "explicit approval" || event.FromStatus != string(row.Status) || event.ToStatus != string(row.Status) {
			t.Fatalf("approval event = %+v", event)
		}
		if args["action"] == "update" && (lifecycle.ChangedBy != "editor" || lifecycle.Reason != "ordinary transition reason") {
			t.Fatalf("ordinary audit = %+v", lifecycle)
		}
		rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id, Descending: true, Limit: 1})
		if err != nil || len(rows) != 1 || rows[0].ID != lifecycle.ID {
			t.Fatalf("approval obscured lifecycle evidence: %+v, %v", rows, err)
		}
		first := liveCall(t, p, "tasks", map[string]any{"action": "list_status_history", "task_id": id, "limit": 1})
		var page statusHistoryResponse[statusHistoryEntry]
		if err := json.Unmarshal(first, &page); err != nil || !page.Pagination.HasMore || len(page.History) != 1 ||
			page.History[0].EventKind != "release_addition_approved" || page.History[0].FromReleaseID == nil || *page.History[0].FromReleaseID != "" {
			t.Fatalf("public first page = %s, %v", first, err)
		}
	}
	_, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, update))
	var refusal *ProtocolError
	if !errors.As(err, &refusal) || refusal.Details["error_kind"] != "release_addition_approval_not_applicable" {
		t.Fatalf("same-destination replay = %v", err)
	}
	liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": before.ID, "release_id": ""})
	_, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{"action": "update", "task_id": before.ID, "release_id": active.ID}))
	if !errors.As(err, &refusal) || refusal.Details["error_kind"] != "release_addition_approval_required" {
		t.Fatalf("re-add without fresh approval = %v", err)
	}
}

func TestReleaseAdditionHistoricalOptionIsPrivate(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	project, err := p.Store().CreateProject(ctx, model.CreateProject{Name: "Private import path"})
	if err != nil {
		t.Fatal(err)
	}
	member, err := p.Store().CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "Task"})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"create", "update"} {
		args := map[string]any{"action": action, "name": "Forged", "imported_record": true}
		if action == "create" {
			args["project_id"] = project.ID
		} else {
			args["task_id"] = member.ID
		}
		_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args))
		var refusal *ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || !strings.Contains(refusal.Message, "imported_record") {
			t.Fatalf("%s accepted historical import flag: %v", action, err)
		}
	}
}

func releaseAdditionFixtureApproval() service.CreateOption {
	actor, reason := "fixture operator", "seed task for release integration test"
	return service.WithReleaseAdditionApproval(taskpolicy.ReleaseAdditionApproval{ApprovedBy: &actor, Reason: &reason})
}
