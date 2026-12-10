package weftlocal

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/sdlc-contract/listpaging"
)

type pagingConformanceT struct{ *testing.T }

func (t pagingConformanceT) Run(name string, run func(listpaging.ConformanceT)) bool {
	return t.T.Run(name, func(st *testing.T) { run(pagingConformanceT{st}) })
}

func TestPublicListPagingConformance(t *testing.T) {
	listpaging.RunConformance(pagingConformanceT{t}, func(st listpaging.ConformanceT, c listpaging.Case) listpaging.Fixture {
		t := st.(pagingConformanceT).T
		p, store := newKnowledgePagingPlugin(t)
		fixture := localPagingFixture{t: t, store: store}
		if c.Surface.Tool != "projects" {
			fixture.project = pagingSeed[*model.Project](t)(store.CreateProject(t.Context(), model.CreateProject{Name: "Paging fixture"})).ID
		}
		args := map[string]any{"action": c.Surface.Action}
		shape := fixture.shapeAndFilters(c.Surface, args)
		read := func(limit, offset int) (listpaging.Response, error) {
			args["limit"], args["offset"] = limit, offset
			raw, err := p.HandleRequest(t.Context(), c.Surface.Tool, mustMarshal(t, args))
			var pe *ProtocolError
			if errors.As(err, &pe) {
				cause, _ := pe.Details["cause"].(string)
				reportedBudget, _ := pe.Details["budget"].(int)
				reportedOffset, _ := pe.Details["offset"].(int)
				return listpaging.Response{Raw: raw, Refusal: &listpaging.Refusal{
					Code: pe.Code, Cause: cause, Budget: reportedBudget, Offset: reportedOffset,
				}}, nil
			}
			return listpaging.Response{Raw: raw}, err
		}
		if c.Mode == listpaging.Walk {
			want := make(map[string]listpaging.Row)
			for i := range 5 {
				row := fixture.seed(c.Surface, i)
				want[row.ID] = row
			}
			// The uncut public response supplies order. Expected IDs and fields
			// come from fixture writes, so it cannot mask omissions or edits.
			control, err := read(c.Limit, 0)
			if err != nil || control.Refusal != nil {
				t.Fatalf("read uncut control: %v %+v", err, control.Refusal)
			}
			rows := orderPagingFixture(t, control.Raw, shape, want)
			WithListPageBudget(c.Budget)(p)
			return listpaging.Fixture{Shape: shape, Rows: rows, Read: read}
		}
		task := fixture.task(strings.Repeat("x", 2*c.Budget), "")
		if c.Mode == listpaging.Metadata {
			// A corrupt timestamp is echoed in the full-query isolation report
			// and in CLI control, even when no readable rows remain.
			_, err := store.DB().ExecContext(t.Context(), "UPDATE tasks SET created_at = ? WHERE id = ?", strings.Repeat("z", c.Budget), task.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
		WithListPageBudget(c.Budget)(p)
		return listpaging.Fixture{Shape: shape, Read: read}
	})
}

func orderPagingFixture(t *testing.T, raw []byte, shape listpaging.Shape, want map[string]listpaging.Row) []listpaging.Row {
	t.Helper()
	if shape.RowsKey != "" {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			t.Fatal(err)
		}
		raw = object[shape.RowsKey]
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	var ordered []listpaging.Row
	for _, item := range items {
		var id string
		if err := json.Unmarshal(item[shape.IDKey], &id); err != nil {
			t.Fatal(err)
		}
		row, ok := want[id]
		if !ok {
			t.Fatalf("unexpected or duplicate control row %q", id)
		}
		ordered = append(ordered, row)
		delete(want, id)
	}
	if len(want) != 0 {
		t.Fatalf("control missed %d fixture rows", len(want))
	}
	return ordered
}

type localPagingFixture struct {
	t          *testing.T
	store      *sqlite.SQLiteStore
	project    string
	taskID     string
	decisionID string
}

func (f *localPagingFixture) shapeAndFilters(surface listpaging.Surface, args map[string]any) listpaging.Shape {
	shape := listpaging.Shape{RowsKey: "items", IDKey: "id", PaginationKey: "pagination", CountKey: "count"}
	switch surface.Action {
	case "list_status_history", "list_gate_evaluations", "list_work_logs":
		f.taskID = f.task("", "").ID
		args["task_id"] = f.taskID
		switch surface.Action {
		case "list_status_history":
			shape.RowsKey, shape.IDKey, shape.CountKey = "history", "changed_by", "returned"
		case "list_gate_evaluations":
			shape.RowsKey, shape.IDKey, shape.CountKey = "gate_evaluations", "progress_id", "returned"
		case "list_work_logs":
			shape = listpaging.Shape{IDKey: "id"}
		}
	case "history":
		f.decisionID = f.decision("").ID
		args["decision_id"] = f.decisionID
	case "list_queue":
		shape.IDKey = "queue_id"
		args["project_id"] = f.project
	default:
		if surface.Tool != "projects" {
			args["project_id"] = f.project
		}
		if surface.Action == "search" {
			args["query"] = "pageprobe"
		}
	}
	return shape
}

func (f *localPagingFixture) seed(surface listpaging.Surface, i int) listpaging.Row {
	t, store := f.t, f.store
	ctx := t.Context()
	body := fmt.Sprintf("%d %s", i, strings.Repeat("é<\"\n", 105))
	field := func(id, key string) listpaging.Row {
		return listpaging.Row{ID: id, Fields: map[string]string{key: body}}
	}
	switch surface.Action {
	case "list_queue":
		id := fmt.Sprintf("queue-%d", i)
		_, err := store.DB().ExecContext(ctx,
			"INSERT INTO task_queue(id,task_id,task_spec,status,created_at,leased_by) VALUES(?,?,'{}','pending','2026-01-01 00:00:00',?)",
			id, f.task("", "").ID, body)
		if err != nil {
			t.Fatal(err)
		}
		return field(id, "lease_holder")
	case "list_status_history":
		actor := fmt.Sprintf("actor-%d", i)
		pagingSeed[*model.StatusTransition](t)(store.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: f.taskID, FromStatus: "todo", ToStatus: "in_progress", ChangedBy: actor, Reason: body,
		}))
		return field(actor, "change_reason")
	case "list_gate_evaluations":
		notes := mustMarshal(t, map[string]any{"kind": "gate_evaluation", "record": map[string]any{"diagnostic": body}})
		row := pagingSeed[*model.TaskProgress](t)(store.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: f.taskID, Notes: string(notes)}))
		return field(row.ID, "diagnostic")
	case "list_work_logs":
		row := pagingSeed[*model.WorkLog](t)(store.CreateWorkLog(ctx, model.CreateWorkLog{TaskID: f.taskID, EventType: "progress", AgentName: "fixture", Summary: body}))
		return field(row.ID, "summary")
	case "history":
		id := fmt.Sprintf("history-%d", i)
		_, err := store.DB().ExecContext(ctx,
			"INSERT INTO knowledge_history(id,decision_id,field_changed,old_value,new_value,changed_by,changed_at) VALUES(?,?,'description','',?,'fixture','2026-01-01T00:00:00.000000000Z')",
			id, f.decisionID, body)
		if err != nil {
			t.Fatal(err)
		}
		return field(id, "new_value")
	}
	switch surface.Tool {
	case "tasks":
		task := f.task(body, body)
		row := field(task.ID, "description")
		row.Fields["acceptance_criteria"] = body
		return row
	case "projects":
		row := pagingSeed[*model.Project](t)(store.CreateProject(ctx, model.CreateProject{Name: fmt.Sprintf("Project %d", i), Description: body}))
		return field(row.ID, "description")
	case "releases":
		row := pagingSeed[*model.Release](t)(store.CreateRelease(ctx, model.CreateRelease{ProjectID: f.project, Name: fmt.Sprintf("Release %d", i), Description: body}))
		return field(row.ID, "description")
	case "epics", "journeys":
		epic := pagingSeed[*model.Epic](t)(store.CreateEpic(ctx, model.CreateEpic{ProjectID: f.project, Name: fmt.Sprintf("Epic %d", i), Description: body}))
		if surface.Tool == "epics" {
			return field(epic.ID, "description")
		}
		row := pagingSeed[*model.Journey](t)(store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Journey", Description: body}))
		return field(row.ID, "description")
	case "designs":
		row := pagingSeed[*model.Design](t)(store.CreateDesign(ctx, model.CreateDesign{TaskID: f.task("", "").ID, Content: body, Author: "fixture"}))
		return field(row.ID, "content")
	case "decisions", "knowledge":
		row := f.decision(body)
		return field(row.ID, "rationale")
	default:
		t.Fatalf("unhandled paging fixture surface %+v", surface)
		return listpaging.Row{}
	}
}

func (f localPagingFixture) task(body, criteria string) *model.Task {
	return pagingSeed[*model.Task](f.t)(f.store.CreateTask(f.t.Context(), model.CreateTask{
		ProjectID: f.project, Title: "Page probe", Description: body, AcceptanceCriteria: criteria,
	}))
}

func (f localPagingFixture) decision(body string) *model.Decision {
	return pagingSeed[*model.Decision](f.t)(f.store.CreateDecision(f.t.Context(), model.CreateDecision{
		ProjectID: f.project, Title: "pageprobe decision", Description: "pageprobe body", Rationale: body,
	}))
}

func pagingSeed[T any](t *testing.T) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}
