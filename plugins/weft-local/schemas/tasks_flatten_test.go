package schemas_test

import (
	"encoding/json"
	"slices"
	"testing"

	"wefthq.dev/weft/core/routing"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// The tasks tool schema is the most demanding one weft-local ships. Flattening
// it here, in the module that owns it, proves the core routing contract holds
// for the real shipped schema without core reading another module's files.
func TestFlattenShippedTasksSchema(t *testing.T) {
	raw, err := schemas.Read("tasks")
	if err != nil {
		t.Fatal(err)
	}
	got, err := routing.Flatten(routing.SchemaSource(raw))
	if err != nil {
		t.Fatalf("Flatten shipped tasks.json: %v", err)
	}
	if got == nil {
		t.Fatal("Flatten returned nil for shipped tasks.json")
	}

	// Anthropic invariants from test/e2e/mcp/mcp_contract_test.go.
	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}
	if published["type"] != "object" {
		t.Errorf("Published.type = %v, want object", published["type"])
	}
	for _, kw := range []string{"oneOf", "allOf", "anyOf"} {
		if _, ok := published[kw]; ok {
			t.Errorf("Published contains top-level %q; Anthropic invariant violated", kw)
		}
	}

	// Every per-action property from the source must surface at top level.
	// The canonical addressing property is the entity-qualified `task_id`
	// (id-flag naming convention); no bare `id` property is declared.
	props, ok := published["properties"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties is %T, want map", published["properties"])
	}
	for _, expected := range []string{"action", "task_id", "project_id", "status", "priority"} {
		if _, ok := props[expected]; !ok {
			keys := make([]string, 0, len(props))
			for k := range props {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			t.Errorf("Published.properties missing %q from shipped tasks schema; got %v", expected, keys)
		}
	}

	// Every action declared in the source must appear in PerAction.
	if len(got.Actions) == 0 {
		t.Fatal("Flatten produced no Actions from shipped tasks.json")
	}
	for _, a := range got.Actions {
		if _, ok := got.PerAction[a]; !ok {
			t.Errorf("PerAction missing entry for action %q", a)
		}
	}
}

// BenchmarkFlattenShippedTasksSchema exercises the largest shipped tool
// schema so allocation savings in routing.Flatten stay visible.
func BenchmarkFlattenShippedTasksSchema(b *testing.B) {
	raw, err := schemas.Read("tasks")
	if err != nil {
		b.Fatal(err)
	}
	src := routing.SchemaSource(raw)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := routing.Flatten(src); err != nil {
			b.Fatalf("Flatten: %v", err)
		}
	}
}
