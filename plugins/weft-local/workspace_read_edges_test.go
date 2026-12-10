package weftlocal

import (
	"encoding/json"
	"errors"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func TestWorkspaceReadEdges(t *testing.T) {
	f := newReadScopeFixture(t)
	t.Setenv("WEFT_WORKSPACE", "single")
	t.Run("nested-task-project", func(t *testing.T) {
		raw, err := f.plugin.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list", "filter": map[string]any{"project_id": f.projects[2]}}))
		if err != nil {
			t.Fatal(err)
		}
		var got scopedReadResponse
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Items) != 1 || got.Items[0].ID != f.ids["tasks"][2] || got.Applied.Source != "explicit" {
			t.Fatalf("nested scope: %s", raw)
		}
	})
	for _, entity := range []string{"journeys", "designs"} {
		t.Run(entity+"-parent-intersection", func(t *testing.T) {
			parent, key := "epics", "epic_id"
			if entity == "designs" {
				parent, key = "tasks", "task_id"
			}
			for _, index := range []int{0, 2} {
				raw, err := f.plugin.HandleRequest(t.Context(), entity, mustMarshal(t, map[string]any{"action": "list", "project_id": f.projects[0], key: f.ids[parent][index]}))
				if err != nil {
					t.Fatal(err)
				}
				var got scopedReadResponse
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				want := 0
				if index == 0 {
					want = 1
				}
				if len(got.Items) != want || got.Applied.Source != "explicit" {
					t.Fatalf("parent must intersect: %s", raw)
				}
			}
		})
	}
	t.Run("all-preserves-archive-filter", func(t *testing.T) {
		archived, err := f.store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: f.projects[0], Name: "archived", Status: "archived"})
		if err != nil {
			t.Fatal(err)
		}
		for _, include := range []bool{false, true} {
			raw, err := f.plugin.HandleRequest(t.Context(), "releases", mustMarshal(t, map[string]any{"action": "list", "all_projects": true, "all_statuses": include}))
			if err != nil {
				t.Fatal(err)
			}
			var got scopedReadResponse
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, row := range got.Items {
				found = found || row.ID == archived.ID
			}
			if found != include || got.Applied.Source != "all" {
				t.Fatalf("scope changed archive policy: %s", raw)
			}
		}
	})
	t.Run("membership-refresh", func(t *testing.T) {
		if err := f.store.UnassignWorkspace(t.Context(), "single", f.projects[0]); err != nil {
			t.Fatal(err)
		}
		_, err := f.plugin.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list"}))
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != scope.RequiredCode {
			t.Fatalf("cached scope survived unassignment: %v", err)
		}
		if _, err := f.store.AssignWorkspace(t.Context(), "single", f.projects[2]); err != nil {
			t.Fatal(err)
		}
		raw, err := f.plugin.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list"}))
		if err != nil {
			t.Fatal(err)
		}
		var got scopedReadResponse
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Items) != 1 || got.Items[0].ID != f.ids["tasks"][2] {
			t.Fatalf("membership not refreshed: %s", raw)
		}
	})
}

func TestWorkspacePartialTaskEcho(t *testing.T) {
	f := newReadScopeFixture(t)
	t.Setenv("WEFT_WORKSPACE", "union")
	for _, index := range []int{0, 2} {
		if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE tasks SET updated_at = 'broken' WHERE id = ?", f.ids["tasks"][index]); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := f.plugin.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list"}))
	if err != nil {
		t.Fatal(err)
	}
	control, ok := coreplugin.DecodeCLIControl(raw)
	if !ok {
		t.Fatalf("missing partial CLI envelope: %s", raw)
	}
	for _, data := range [][]byte{raw, []byte(control.Stdout)} {
		var got scopedReadResponse
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		var diagnostic struct {
			Count int `json:"isolated_count"`
		}
		if err := json.Unmarshal(data, &diagnostic); err != nil {
			t.Fatal(err)
		}
		if diagnostic.Count != 1 || len(got.Items) != 1 || got.Items[0].ID != f.ids["tasks"][1] || got.Applied.Source != "workspace" || len(got.Applied.Scope.ProjectIDs) != 2 {
			t.Fatalf("partial scope/foreign diagnostics: %s", data)
		}
	}
}

func TestReleaseArchiveEchoMatchesStorageStatusPolicy(t *testing.T) {
	p, store := newKnowledgePagingPlugin(t)
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "archive-echo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"in_progress", "archived"} {
		if _, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project.ID, Name: status, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		status           string
		include, applied bool
		count            int
	}{
		{"", false, false, 1}, {"", true, true, 2}, {"archived", false, true, 1}, {"in_progress", false, true, 1},
	} {
		raw, err := p.HandleRequest(t.Context(), "releases", mustMarshal(t, map[string]any{"action": "list", "project_id": project.ID, "status": tc.status, "all_statuses": tc.include}))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Items []struct {
				Status string `json:"status"`
			} `json:"items"`
			Applied struct {
				IncludeArchived bool   `json:"include_archived"`
				Status          string `json:"status"`
			} `json:"applied_filters"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Items) != tc.count || got.Applied.IncludeArchived != tc.applied || got.Applied.Status != tc.status {
			t.Fatalf("policy %+v: %s", tc, raw)
		}
		for _, item := range got.Items {
			if tc.status != "" && item.Status != tc.status || !tc.applied && item.Status == "archived" {
				t.Fatalf("policy %+v: %s", tc, raw)
			}
		}
		t.Logf("status=%q requested_include=%v applied_include=%v rows=%d", tc.status, tc.include, got.Applied.IncludeArchived, len(got.Items))
	}
}
