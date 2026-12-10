package workspacescope

import (
	"encoding/json"
	"testing"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func TestEchoOnlyAppliedOptions(t *testing.T) {
	raw, err := Echo(json.RawMessage(`{"items":[],"applied_filters":{"status":"stale","existing":"kept"}}`), scope.Result{Source: "all", AllProjects: true}, map[string]any{"status": "", "epic_id": "", "label": "repo:weft", "include_archived": false, "offset": 0})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Applied map[string]any `json:"applied_filters"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"status", "epic_id"} {
		if _, ok := out.Applied[key]; ok {
			t.Errorf("omitted option %s echoed as applied: %s", key, raw)
		}
	}
	if out.Applied["label"] != "repo:weft" || out.Applied["include_archived"] != false || out.Applied["offset"] != float64(0) || out.Applied["existing"] != "kept" {
		t.Fatalf("lost applied option: %s", raw)
	}
}
