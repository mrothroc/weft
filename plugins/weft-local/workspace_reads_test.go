package weftlocal

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

type readScopeFixture struct {
	plugin   *Plugin
	store    *sqlite.SQLiteStore
	projects []string
	ids      map[string][]string
}

func newReadScopeFixture(t *testing.T) readScopeFixture {
	t.Helper()
	p, s := newKnowledgePagingPlugin(t)
	f := readScopeFixture{plugin: p, store: s, ids: map[string][]string{}}
	for i := 0; i < 3; i++ {
		project, err := s.CreateProject(t.Context(), model.CreateProject{Name: fmt.Sprintf("scope-project-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		f.projects = append(f.projects, project.ID)
		labels := []string{"repo:other"}
		if i != 1 {
			labels = []string{"repo:weft"}
		}
		release, err := s.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project.ID, Name: "scopeprobe release", Labels: labels})
		if err != nil {
			t.Fatal(err)
		}
		epic, err := s.CreateEpic(t.Context(), model.CreateEpic{ProjectID: project.ID, Name: "scopeprobe epic"})
		if err != nil {
			t.Fatal(err)
		}
		journey, err := s.CreateJourney(t.Context(), model.CreateJourney{EpicID: epic.ID, Name: "scopeprobe journey"})
		if err != nil {
			t.Fatal(err)
		}
		task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "scopeprobe task"})
		if err != nil {
			t.Fatal(err)
		}
		design, err := s.CreateDesign(t.Context(), model.CreateDesign{TaskID: task.ID, Content: "scopeprobe design", Author: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		decision, err := s.CreateDecision(t.Context(), model.CreateDecision{ProjectID: project.ID, Title: "scopeprobe decision", Description: "scopeprobe body"})
		if err != nil {
			t.Fatal(err)
		}
		for entity, id := range map[string]string{"releases": release.ID, "epics": epic.ID, "journeys": journey.ID, "tasks": task.ID, "designs": design.ID, "decisions": decision.ID, "knowledge": decision.ID} {
			f.ids[entity] = append(f.ids[entity], id)
		}
	}
	for _, w := range []struct {
		name  string
		count int
	}{{"single", 1}, {"union", 2}, {"empty", 0}} {
		if _, err := s.CreateWorkspace(t.Context(), model.CreateWorkspace{Name: w.name}); err != nil {
			t.Fatal(err)
		}
		for _, id := range f.projects[:w.count] {
			if _, err := s.AssignWorkspace(t.Context(), w.name, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

type scopedReadResponse struct {
	Items []struct {
		ID string `json:"id"`
	} `json:"items"`
	Applied struct {
		Source string `json:"source"`
		Scope  struct {
			ProjectIDs  []string `json:"project_ids"`
			AllProjects bool     `json:"all_projects"`
		} `json:"scope"`
		Workspace *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"workspace"`
	} `json:"applied_filters"`
	Pagination struct {
		HasMore bool `json:"has_more"`
	} `json:"pagination"`
	TotalCount int `json:"total_count"`
	CorpusSize int `json:"corpus_size"`
}

func TestWorkspaceScopedReads(t *testing.T) {
	f := newReadScopeFixture(t)
	for _, surface := range []struct{ entity, action string }{{"releases", "list"}, {"tasks", "list"}, {"epics", "list"}, {"journeys", "list"}, {"designs", "list"}, {"decisions", "list"}, {"decisions", "search"}, {"knowledge", "search"}} {
		t.Run(surface.entity+"."+surface.action, func(t *testing.T) {
			for _, tc := range []struct {
				name, workspace, source, code string
				indices                       []int
				extra                         map[string]any
			}{
				{name: "single-project", workspace: "single", source: "workspace", indices: []int{0}},
				{name: "two-project-union", workspace: "union", source: "workspace", indices: []int{0, 1}},
				{name: "unbound-refusal", code: scope.RequiredCode},
				{name: "zero-project-refusal", workspace: "empty", code: scope.RequiredCode},
				{name: "missing-workspace-refusal", workspace: "missing", code: scope.RequiredCode},
				{name: "all-projects", source: "all", indices: []int{0, 1, 2}, extra: map[string]any{"all_projects": true}},
				{name: "explicit-beats-workspace", workspace: "union", source: "explicit", indices: []int{2}, extra: map[string]any{"project_id": f.projects[2]}},
				{name: "blank-project", workspace: "single", code: scope.InvalidCode, extra: map[string]any{"project_id": ""}},
				{name: "conflicting-arguments", workspace: "single", code: scope.InvalidCode, extra: map[string]any{"project_id": f.projects[0], "all_projects": true}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv("WEFT_WORKSPACE", tc.workspace)
					params := map[string]any{"action": surface.action}
					if surface.action == "search" {
						params["query"] = "scopeprobe"
					}
					for k, v := range tc.extra {
						params[k] = v
					}
					raw, err := f.plugin.HandleRequest(t.Context(), surface.entity, mustMarshal(t, params))
					if tc.code != "" {
						var pe *ProtocolError
						if !errors.As(err, &pe) || pe.Code != tc.code {
							t.Fatalf("refusal: got %v want %s; response=%s", err, tc.code, raw)
						}
						if tc.code == scope.RequiredCode && pe.Message != scope.RequiredMessage {
							t.Fatalf("refusal message=%q", pe.Message)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					var got scopedReadResponse
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatal(err)
					}
					ids, want, projects := []string{}, []string{}, []string{}
					for _, row := range got.Items {
						ids = append(ids, row.ID)
					}
					for _, i := range tc.indices {
						want = append(want, f.ids[surface.entity][i])
						projects = append(projects, f.projects[i])
					}
					sort.Strings(ids)
					sort.Strings(want)
					sort.Strings(projects)
					if !reflect.DeepEqual(ids, want) {
						t.Errorf("rows: got %v want %v (no foreign project)", ids, want)
					}
					if tc.source == "all" {
						projects = []string{}
					}
					if got.Applied.Source != tc.source || got.Applied.Scope.AllProjects != (tc.source == "all") || !reflect.DeepEqual(got.Applied.Scope.ProjectIDs, projects) {
						t.Errorf("applied_filters: got %+v want source=%s projects=%v", got.Applied, tc.source, projects)
					}
					if tc.source == "workspace" {
						if got.Applied.Workspace == nil || got.Applied.Workspace.Name != tc.workspace || got.Applied.Workspace.ID == "" {
							t.Errorf("workspace echo: %+v", got.Applied.Workspace)
						}
					} else if got.Applied.Workspace != nil {
						t.Error("explicit/all echoed workspace")
					}
					if surface.entity == "knowledge" && (got.TotalCount != len(want) || got.CorpusSize != len(want)) {
						t.Errorf("foreign knowledge counts: total=%d corpus=%d want=%d", got.TotalCount, got.CorpusSize, len(want))
					}
				})
			}
		})
	}
}

func TestWorkspaceLabelIntersectionAndPagination(t *testing.T) {
	f := newReadScopeFixture(t)
	t.Setenv("WEFT_WORKSPACE", "union")
	raw, err := f.plugin.HandleRequest(t.Context(), "releases", mustMarshal(t, map[string]any{"action": "list", "label": "repo:weft"}))
	if err != nil {
		t.Fatal(err)
	}
	var got scopedReadResponse
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].ID != f.ids["releases"][0] {
		t.Fatalf("label must intersect workspace: %s", raw)
	}
	for _, surface := range []string{"releases", "tasks", "epics", "journeys", "designs", "decisions", "knowledge"} {
		t.Run(surface, func(t *testing.T) {
			seen := map[string]bool{}
			for offset := 0; offset < 2; offset++ {
				params := map[string]any{"action": "list", "limit": 1, "offset": offset}
				if surface == "knowledge" {
					params["action"] = "search"
					params["query"] = "scopeprobe"
				}
				raw, err := f.plugin.HandleRequest(t.Context(), surface, mustMarshal(t, params))
				if err != nil {
					t.Fatal(err)
				}
				var got scopedReadResponse
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if len(got.Items) != 1 || got.Pagination.HasMore != (offset == 0) {
					t.Fatalf("pagination after union: %s", raw)
				}
				seen[got.Items[0].ID] = true
			}
			if len(seen) != 2 || !seen[f.ids[surface][0]] || !seen[f.ids[surface][1]] {
				t.Fatalf("union pages: %v", seen)
			}
		})
	}
}
