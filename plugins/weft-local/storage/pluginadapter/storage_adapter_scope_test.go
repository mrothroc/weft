package pluginadapter

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

func TestStorageAdapterResolvedProjectSet(t *testing.T) {
	for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs"} {
		for _, tc := range []struct {
			name, project, want string
			ids                 []string
			empty, unsupported  bool
		}{
			{name: "singleton", ids: []string{"selected"}, want: "selected"},
			{name: "deduplicated-singleton", ids: []string{"selected", "selected"}, want: "selected"},
			{name: "empty-set", ids: []string{}, empty: true},
			{name: "intersection-empty", project: "other", ids: []string{"selected"}, empty: true},
			{name: "intersection-selected", project: "selected", ids: []string{"selected", "other"}, want: "selected"},
			{name: "union-cannot-widen", ids: []string{"selected", "other"}, unsupported: true},
			{name: "blank-cannot-be-all", ids: []string{""}, unsupported: true},
		} {
			t.Run(entity+"/"+tc.name, func(t *testing.T) {
				adapter, transport := setupStorageAdapter()
				transport.response = json.RawMessage(`{"data":[{"id":"row"}]}`)
				var err error
				var count int
				switch entity {
				case "releases":
					rows, e := adapter.ListReleases(t.Context(), storage.ReleaseFilter{ProjectID: tc.project, ProjectIDs: tc.ids})
					count, err = len(rows), e
				case "tasks":
					rows, e := adapter.ListTasks(t.Context(), storage.TaskFilter{ProjectID: tc.project, ProjectIDs: tc.ids})
					count, err = len(rows), e
				case "epics":
					rows, e := adapter.ListEpics(t.Context(), storage.EpicFilter{ProjectID: tc.project, ProjectIDs: tc.ids})
					count, err = len(rows), e
				case "journeys":
					rows, e := adapter.ListJourneys(t.Context(), storage.JourneyFilter{ProjectID: tc.project, ProjectIDs: tc.ids})
					count, err = len(rows), e
				case "designs":
					rows, e := adapter.ListDesigns(t.Context(), storage.DesignFilter{ProjectID: tc.project, ProjectIDs: tc.ids})
					count, err = len(rows), e
				}
				if tc.unsupported {
					if !errors.Is(err, model.ErrServiceUnavailable) || len(transport.lastParams) != 0 {
						t.Fatalf("unsupported resolved set must fail before routing: err=%v request=%s", err, transport.lastParams)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if tc.empty {
					if count != 0 || len(transport.lastParams) != 0 {
						t.Fatalf("empty intersection must not route an unrestricted query: rows=%d request=%s", count, transport.lastParams)
					}
					return
				}
				var sent struct {
					Filter struct {
						ProjectID   string `json:"project_id"`
						AllProjects bool   `json:"all_projects"`
					}
				}
				if err := json.Unmarshal(transport.lastParams, &sent); err != nil {
					t.Fatal(err)
				}
				if count != 1 || sent.Filter.ProjectID != tc.want || sent.Filter.AllProjects {
					t.Fatalf("resolved project set was dropped: rows=%d request=%s", count, transport.lastParams)
				}
			})
		}
	}
}

func TestKnowledgeAdapterResolvedProjectsFailClosed(t *testing.T) {
	for _, action := range []string{"list", "search", "knowledge"} {
		t.Run(action, func(t *testing.T) {
			adapter, transport := setupStorageAdapter()
			var err error
			switch action {
			case "list":
				_, err = adapter.ListDecisions(t.Context(), storage.DecisionFilter{ProjectIDs: []string{"p1", "p2"}})
			case "search":
				_, err = adapter.SearchDecisions(t.Context(), storage.DecisionSearchFilter{ProjectIDs: []string{"p1", "p2"}})
			case "knowledge":
				_, err = adapter.SearchKnowledge(t.Context(), "query", storage.DecisionFilter{ProjectIDs: []string{"p1", "p2"}})
			}
			if !errors.Is(err, model.ErrServiceUnavailable) || len(transport.lastParams) != 0 {
				t.Fatalf("resolved set widened: err=%v routing=%s", err, transport.lastParams)
			}
			t.Logf("%s refuses before routing: %v", action, err)
		})
	}
}
