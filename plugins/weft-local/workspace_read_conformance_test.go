package weftlocal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

type readConformanceT struct{ *testing.T }

func (t readConformanceT) Run(name string, f func(scope.ConformanceT)) bool {
	return t.T.Run(name, func(st *testing.T) { f(readConformanceT{st}) })
}

func TestWorkspaceRealReadConformance(t *testing.T) {
	active := 0
	got := scope.RunReadConformance(readConformanceT{t}, func(ct scope.ConformanceT, c scope.ReadCase) scope.ReadResult {
		t := ct.(readConformanceT).T
		active++
		if active != 1 {
			t.Fatalf("prior case cleanup has not run: %d active fixtures", active)
		}
		t.Cleanup(func() { active-- })
		return localReadCase(t, c)
	})
	if active != 0 {
		t.Fatalf("last case cleanup has not run: %d active fixtures", active)
	}
	if diff := scope.DiffReadVerdicts(got, scope.ExpectedReadVerdicts()); len(diff) != 0 {
		t.Fatal(diff)
	}
	t.Logf("Executed %d real read conformance cases", len(got))
	t.Log("Local absent/NULL logical ownership uses legacy empty direct IDs or absent parents; direct SQL NULL is forbidden by NOT NULL constraints. No local SQL-NULL storage claim.")
}

func localReadCase(t *testing.T, c scope.ReadCase) scope.ReadResult {
	t.Helper()
	f := newReadScopeFixture(t)
	projects := map[string]string{}
	logical := map[string]string{}
	for i, physical := range f.projects {
		key := fmt.Sprintf("p%d", i+1)
		projects[key] = physical
		logical[physical] = key
	}
	rows := map[string]string{}
	for i, id := range f.ids[c.Surface.Entity] {
		rows[id] = fmt.Sprintf("r%d", i+1)
	}
	if len(c.Rows) == 4 {
		rows[seedReadCandidate(t, f, c.Surface.Entity, c.Rows[3])] = c.Rows[3].ID
	}
	workspaceID := ""
	if c.Scope.Workspace.ID != "" {
		w, err := f.store.CreateWorkspace(t.Context(), model.CreateWorkspace{Name: "main"})
		if err != nil {
			t.Fatal(err)
		}
		workspaceID = w.ID
		for _, id := range c.Scope.Workspace.ProjectIDs {
			if _, err := f.store.AssignWorkspace(t.Context(), "main", projects[id]); err != nil {
				t.Fatal(err)
			}
		}
	}
	name := ""
	if c.Scope.Bound {
		name = "main"
	}
	t.Setenv("WEFT_WORKSPACE", name)
	params := map[string]any{"action": c.Surface.Action}
	if c.Surface.Action == "search" {
		params["query"] = "scopeprobe"
	}
	if c.Scope.Request.ProjectID != nil {
		id := *c.Scope.Request.ProjectID
		if physical, ok := projects[id]; ok {
			id = physical
		}
		params["project_id"] = id
	}
	if c.Scope.Request.AllProjects {
		params["all_projects"] = true
	}
	raw, err := f.plugin.HandleRequest(t.Context(), c.Surface.Entity, mustMarshal(t, params))
	if err != nil {
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("real handler: %v", err)
		}
		return scope.ReadResult{Scope: scope.Result{Code: pe.Code, Message: pe.Message}}
	}
	var response scopedReadResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	actual := scope.ReadResult{Scope: scope.Result{Source: response.Applied.Source, AllProjects: response.Applied.Scope.AllProjects}}
	for _, row := range response.Items {
		id, ok := rows[row.ID]
		if !ok {
			id = "unexpected:" + row.ID
		}
		actual.IDs = append(actual.IDs, id)
	}
	for _, physical := range response.Applied.Scope.ProjectIDs {
		id, ok := logical[physical]
		if !ok {
			id = "unexpected:" + physical
		}
		actual.Scope.ProjectIDs = append(actual.Scope.ProjectIDs, id)
	}
	sort.Strings(actual.Scope.ProjectIDs)
	if w := response.Applied.Workspace; w != nil {
		actual.Scope.WorkspaceName = w.Name
		actual.Scope.WorkspaceID = w.ID
		if w.ID == workspaceID {
			actual.Scope.WorkspaceID = "w1"
		}
	}
	return actual
}

func seedReadCandidate(t *testing.T, f readScopeFixture, entity string, row scope.ReadRow) string {
	t.Helper()
	owner := row.Ownership
	project := f.projects[0]
	if owner.Value != nil && *owner.Value == "p2" {
		project = f.projects[1]
	}
	unassigned := !owner.Present || owner.Value == nil || *owner.Value == ""
	var id, updateID, statement string
	switch entity {
	case "releases":
		v, err := f.store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project, Name: "scopeprobe candidate"})
		if err != nil {
			t.Fatal(err)
		}
		id = v.ID
		statement = "UPDATE releases SET project_id = '' WHERE id = ?"
		updateID = id
	case "tasks":
		v, err := f.store.CreateTask(t.Context(), model.CreateTask{ProjectID: project, Title: "scopeprobe candidate"})
		if err != nil {
			t.Fatal(err)
		}
		id = v.ID
		statement = "UPDATE tasks SET project_id = '' WHERE id = ?"
		updateID = id
	case "epics":
		v, err := f.store.CreateEpic(t.Context(), model.CreateEpic{ProjectID: project, Name: "scopeprobe candidate"})
		if err != nil {
			t.Fatal(err)
		}
		id = v.ID
		statement = "UPDATE epics SET project_id = '' WHERE id = ?"
		updateID = id
	case "decisions", "knowledge":
		v, err := f.store.CreateDecision(t.Context(), model.CreateDecision{ProjectID: project, Title: "scopeprobe candidate", Description: "scopeprobe body"})
		if err != nil {
			t.Fatal(err)
		}
		id = v.ID
		statement = "UPDATE decisions SET project_id = '' WHERE id = ?"
		updateID = id
	case "journeys":
		parent, err := f.store.CreateEpic(t.Context(), model.CreateEpic{ProjectID: project, Name: "candidate owner"})
		if err != nil {
			t.Fatal(err)
		}
		parentID := parent.ID
		if !owner.ParentPresent {
			parentID = ""
		}
		v, err := f.store.CreateJourney(t.Context(), model.CreateJourney{EpicID: parentID, Name: "scopeprobe candidate"})
		if err != nil {
			t.Fatal(err)
		}
		id = v.ID
		statement = "UPDATE epics SET project_id = '' WHERE id = ?"
		updateID = parent.ID
	case "designs":
		parent, err := f.store.CreateTask(t.Context(), model.CreateTask{ProjectID: project, Title: "candidate owner"})
		if err != nil {
			t.Fatal(err)
		}
		v, err := f.store.CreateDesign(t.Context(), model.CreateDesign{TaskID: parent.ID, Content: "scopeprobe candidate", Author: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		id = v.ID
		statement = "UPDATE tasks SET project_id = '' WHERE id = ?"
		updateID = parent.ID
		if !owner.ParentPresent {
			statement = "DELETE FROM tasks WHERE id = ?"
			unassigned = true
		}
	default:
		t.Fatalf("unknown surface %s", entity)
	}
	if unassigned {
		// Only this isolated legacy fixture connection disables FK enforcement.
		conn, err := f.store.DB().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
		if _, err := conn.ExecContext(t.Context(), "PRAGMA foreign_keys = OFF"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := conn.ExecContext(t.Context(), "PRAGMA foreign_keys = ON"); err != nil {
				t.Error(err)
			}
		}()
		if _, err := conn.ExecContext(t.Context(), statement, updateID); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestReadCandidateParentlessJourney(t *testing.T) {
	f := newReadScopeFixture(t)
	project := "p1"
	id := seedReadCandidate(t, f, "journeys", scope.ReadRow{ID: "candidate", ParentBacked: true, Ownership: scope.Ownership{Present: true, Value: &project, ParentPresent: false}})
	var parent, owner sql.NullString
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT j.epic_id, e.project_id FROM user_journeys j LEFT JOIN epics e ON e.id=j.epic_id WHERE j.id=?", id).Scan(&parent, &owner); err != nil {
		t.Fatal(err)
	}
	if parent.Valid || owner.Valid {
		t.Fatalf("candidate is not parentless/unassigned: parent=%+v owner=%+v", parent, owner)
	}
	t.Log("stored journey epic_id IS NULL; LEFT JOIN effective project_id IS NULL")
	t.Setenv("WEFT_WORKSPACE", "single")
	for _, all := range []bool{false, true} {
		raw, err := f.plugin.HandleRequest(t.Context(), "journeys", mustMarshal(t, map[string]any{"action": "list", "all_projects": all}))
		if err != nil {
			t.Fatal(err)
		}
		var response scopedReadResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range response.Items {
			if row.ID == id {
				found = true
			}
		}
		if found != all {
			t.Fatalf("unassigned candidate all=%v found=%v: %s", all, found, raw)
		}
		t.Logf("all_projects=%v includes parentless candidate=%v", all, found)
	}
}
