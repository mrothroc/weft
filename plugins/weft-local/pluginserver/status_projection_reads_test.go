//go:build unix

package pluginserver

import (
	"encoding/json"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// The caller drives a real dispatched run through every internal route first.
// Inspect public get/list responses both during implementation and at completion.
func assertProjectedPublicTaskReads(t *testing.T, p *weftlocal.Plugin, id string, want model.TaskStatus) {
	t.Helper()
	for _, route := range []string{"design_resume", "design_claimed", "implement_design"} {
		if model.IsTaskStatus(route) {
			t.Fatalf("route %q is a public status", route)
		}
	}
	projectID := ""
	for _, action := range []string{"get", "list"} {
		args := map[string]any{"action": action}
		if action == "get" {
			args["task_id"] = id
		} else {
			args["project_id"] = projectID
		}
		request, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.HandleRequest(t.Context(), "tasks", request)
		if err != nil {
			t.Fatalf("tasks %s: %v", action, err)
		}
		var response any
		if err = json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		found := false
		var visit func(any)
		visit = func(v any) {
			switch node := v.(type) {
			case map[string]any:
				if node["id"] == id {
					found = true
					if value, ok := node["project_id"].(string); ok {
						projectID = value
					}
					if node["status"] != string(want) {
						t.Fatalf("tasks %s returned noncanonical status: %s", action, raw)
					}
				}
				for _, child := range node {
					visit(child)
				}
			case []any:
				for _, child := range node {
					visit(child)
				}
			}
		}
		visit(response)
		if !found {
			t.Fatalf("tasks %s did not include the traversed task: %s", action, raw)
		}
	}
}
