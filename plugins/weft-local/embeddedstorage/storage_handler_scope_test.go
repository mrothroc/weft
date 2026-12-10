package embeddedstorage

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func TestStorageWorkspaceScopedLists(t *testing.T) {
	s, err := sqlite.New(filepath.Join(t.TempDir(), "scope.db"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ids := map[string][]string{}
	projects := []string{}
	for i := 0; i < 3; i++ {
		p, err := s.CreateProject(t.Context(), model.CreateProject{Name: fmt.Sprintf("project-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		projects = append(projects, p.ID)
		r, err := s.CreateRelease(t.Context(), model.CreateRelease{ProjectID: p.ID, Name: "release"})
		if err != nil {
			t.Fatal(err)
		}
		e, err := s.CreateEpic(t.Context(), model.CreateEpic{ProjectID: p.ID, Name: "epic"})
		if err != nil {
			t.Fatal(err)
		}
		j, err := s.CreateJourney(t.Context(), model.CreateJourney{EpicID: e.ID, Name: "journey"})
		if err != nil {
			t.Fatal(err)
		}
		task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: p.ID, Title: "task"})
		if err != nil {
			t.Fatal(err)
		}
		design, err := s.CreateDesign(t.Context(), model.CreateDesign{TaskID: task.ID, Content: "design", Author: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		for entity, id := range map[string]string{"releases": r.ID, "epics": e.ID, "journeys": j.ID, "tasks": task.ID, "designs": design.ID} {
			ids[entity] = append(ids[entity], id)
		}
	}
	for _, w := range []struct {
		name string
		n    int
	}{{"single", 1}, {"union", 2}, {"empty", 0}} {
		if _, err := s.CreateWorkspace(t.Context(), model.CreateWorkspace{Name: w.name}); err != nil {
			t.Fatal(err)
		}
		for _, id := range projects[:w.n] {
			if _, err := s.AssignWorkspace(t.Context(), w.name, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, s)
	for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs"} {
		t.Run(entity, func(t *testing.T) {
			for _, tc := range []struct {
				name, workspace, source, code string
				indices                       []int
				filter                        map[string]any
			}{
				{name: "single", workspace: "single", source: "workspace", indices: []int{0}},
				{name: "union", workspace: "union", source: "workspace", indices: []int{0, 1}},
				{name: "unbound", code: scope.RequiredCode},
				{name: "zero-project", workspace: "empty", code: scope.RequiredCode},
				{name: "missing-workspace", workspace: "missing", code: scope.RequiredCode},
				{name: "all", workspace: "union", source: "all", indices: []int{0, 1, 2}, filter: map[string]any{"all_projects": true}},
				{name: "explicit", workspace: "union", source: "explicit", indices: []int{2}, filter: map[string]any{"project_id": projects[2]}},
				{name: "blank", workspace: "union", code: scope.InvalidCode, filter: map[string]any{"project_id": ""}},
				{name: "conflict", workspace: "union", code: scope.InvalidCode, filter: map[string]any{"project_id": projects[0], "all_projects": true}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv("WEFT_WORKSPACE", tc.workspace)
					request, err := json.Marshal(map[string]any{"entity": entity, "filter": tc.filter})
					if err != nil {
						t.Fatal(err)
					}
					raw, err := d.handlerFor("list")(t.Context(), request)
					if tc.code != "" {
						var pe *ProtocolError
						if !errors.As(err, &pe) || pe.Code != tc.code {
							t.Fatalf("refusal: got %v want %s; response=%s", err, tc.code, raw)
						}
						if tc.code == scope.RequiredCode && pe.Message != scope.RequiredMessage {
							t.Fatalf("refusal message: %s", pe.Message)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					var got struct {
						Data    []struct{ ID string }
						Applied struct {
							Source string
							Scope  struct {
								ProjectIDs  []string `json:"project_ids"`
								AllProjects bool     `json:"all_projects"`
							}
							Workspace *struct{ ID, Name string }
						} `json:"applied_filters"`
					}
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatal(err)
					}
					actual, want, ps := []string{}, []string{}, []string{}
					for _, row := range got.Data {
						actual = append(actual, row.ID)
					}
					for _, i := range tc.indices {
						want = append(want, ids[entity][i])
						ps = append(ps, projects[i])
					}
					sort.Strings(actual)
					sort.Strings(want)
					sort.Strings(ps)
					if !reflect.DeepEqual(actual, want) {
						t.Errorf("rows: got %v want %v (no foreign project)", actual, want)
					}
					if tc.source == "all" {
						ps = []string{}
					}
					if got.Applied.Source != tc.source || got.Applied.Scope.AllProjects != (tc.source == "all") || !reflect.DeepEqual(got.Applied.Scope.ProjectIDs, ps) {
						t.Errorf("scope echo: %s", raw)
					}
					if tc.source == "workspace" && (got.Applied.Workspace == nil || got.Applied.Workspace.Name != tc.workspace || got.Applied.Workspace.ID == "") {
						t.Errorf("workspace echo: %s", raw)
					}
				})
			}
		})
	}
}

func TestScopedListEnvelopeKeepsProjectSetInsideScope(t *testing.T) {
	ids := []string{"p1", "p2"}
	for _, filter := range []any{
		storage.ReleaseFilter{ProjectID: "p1", ProjectIDs: ids}, storage.TaskFilter{ProjectID: "p1", ProjectIDs: ids},
		storage.EpicFilter{ProjectID: "p1", ProjectIDs: ids}, storage.JourneyFilter{ProjectID: "p1", ProjectIDs: ids}, storage.DesignFilter{ProjectID: "p1", ProjectIDs: ids},
	} {
		raw, err := scopedListEnvelope([]string{}, scope.Result{Source: "workspace", ProjectIDs: ids}, filter)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Applied map[string]json.RawMessage `json:"applied_filters"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out.Applied["project_id"] != nil || out.Applied["project_ids"] != nil {
			t.Fatalf("%T leaks scope: %s", filter, raw)
		}
		var appliedScope struct {
			ProjectIDs []string `json:"project_ids"`
		}
		if err := json.Unmarshal(out.Applied["scope"], &appliedScope); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(appliedScope.ProjectIDs, ids) {
			t.Fatalf("scope missing: %s", raw)
		}
	}
}
