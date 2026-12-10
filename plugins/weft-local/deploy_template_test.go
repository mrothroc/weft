package weftlocal

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// MCP prose filter.release_id denotes the nested filter object, not a literal
// dotted JSON key. Keep the deployed template's supported alternate spelling.
func TestDeployTemplateNestedReleaseFilter(t *testing.T) {
	f := newReadScopeFixture(t)
	rel, err := f.store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: f.projects[0], Name: "target"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.store.CreateTask(t.Context(), model.CreateTask{ProjectID: f.projects[0], ReleaseID: rel.ID, Title: "target"})
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"action": "list", "project_id": f.projects[0], "filter": map[string]any{"release_id": rel.ID}}
	raw, err := f.plugin.HandleRequest(t.Context(), "tasks", mustMarshal(t, params))
	if err != nil {
		t.Fatal(err)
	}
	var got scopedReadResponse
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].ID != task.ID || got.Applied.Source != "explicit" {
		t.Fatalf("nested release filter: %s", raw)
	}
	t.Logf("nested filter.release_id accepted; one matching task, source=%s", got.Applied.Source)
}
