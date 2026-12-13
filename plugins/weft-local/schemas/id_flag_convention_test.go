package schemas

import (
	"encoding/json"
	"testing"
)

// TestIDFlagConvention enforces the CLI id-flag naming convention across the
// weft-local tool schemas: for every action that targets a single entity by
// its own id, the schema's canonical id property is the entity-qualified name
// (`<entity>_id`) and it declares `x-weft-cli-aliases` containing the generic
// "id" token so `--id` and the positional argument keep working. This is the
// host half of the cross-repo lockstep convention (cloud enforces the same via
// its parity suite); the shared contract is that host and cloud agree on the
// canonical id property per (tool, action) with no flag-naming divergence.
//
// The expected table is explicit rather than heuristic so a new single-entity
// action that forgets the convention fails loudly here.
func TestIDFlagConvention(t *testing.T) {
	// tool -> action -> canonical entity-qualified id property.
	expected := map[string]map[string]string{
		"tasks":     {"get": "task_id", "update": "task_id", "delete": "task_id"},
		"releases":  {"get": "release_id", "update": "release_id", "delete": "release_id", "archive": "release_id", "unarchive": "release_id", "review": "release_id"},
		"projects":  {"get": "project_id", "update": "project_id", "delete": "project_id"},
		"journeys":  {"get": "journey_id", "update": "journey_id", "delete": "journey_id"},
		"epics":     {"get": "epic_id", "update": "epic_id", "delete": "epic_id"},
		"designs":   {"get": "design_id", "update": "design_id", "delete": "design_id"},
		"decisions": {"get": "decision_id", "answer": "request_id", "await": "request_id", "cancel": "request_id"},
		"knowledge": {"get": "decision_id", "history": "decision_id"},
	}

	for tool, actions := range expected {
		tool, actions := tool, actions
		t.Run(tool, func(t *testing.T) {
			raw, err := Read(tool)
			if err != nil {
				t.Fatalf("read schema %q: %v", tool, err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("parse schema %q: %v", tool, err)
			}
			for action, canonical := range actions {
				branch := findActionBranch(t, doc, action)
				props, _ := branch["properties"].(map[string]any)
				if props == nil {
					t.Fatalf("%s/%s: no properties", tool, action)
				}
				// The canonical entity-qualified property must exist.
				def, ok := props[canonical].(map[string]any)
				if !ok {
					t.Fatalf("%s/%s: expected canonical id property %q; got id-ish %v", tool, action, canonical, idishKeys(props))
				}
				// It must declare the generic "id" alias.
				if !aliasesContain(def, "id") {
					t.Fatalf("%s/%s: property %q must declare x-weft-cli-aliases containing \"id\" (so --id + positional keep working)", tool, action, canonical)
				}
				// No bare `id` may coexist as the canonical (it would shadow the
				// entity-qualified flag and re-fork the convention).
				if canonical != "id" {
					if _, hasBare := props["id"]; hasBare {
						t.Fatalf("%s/%s: canonical is %q but a bare `id` property is still declared; remove it", tool, action, canonical)
					}
				}
			}
		})
	}
}

// TestRemoveDepRecordIDHasAlias guards the record-id actions (remove_dep,
// keyed by the dependency record's own dependency_id): they must declare the
// generic `id` alias so `weft <tool> remove_dep <id>` positional keeps working.
// This is the gap that regressed when the flattened bare `id` (previously
// supplied by the renamed get/update/delete branches) disappeared — with no
// alias on dependency_id the positional fell through to the wrong flattened
// entity id.
func TestRemoveDepRecordIDHasAlias(t *testing.T) {
	for _, tool := range []string{"tasks", "releases"} {
		t.Run(tool, func(t *testing.T) {
			raw, err := Read(tool)
			if err != nil {
				t.Fatalf("read %s: %v", tool, err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("parse %s: %v", tool, err)
			}
			branch := findActionBranch(t, doc, "remove_dep")
			props, _ := branch["properties"].(map[string]any)
			def, ok := props["dependency_id"].(map[string]any)
			if !ok {
				t.Fatalf("%s/remove_dep: expected dependency_id property", tool)
			}
			if !aliasesContain(def, "id") {
				t.Fatalf("%s/remove_dep: dependency_id must declare x-weft-cli-aliases containing \"id\" so positional + --id keep working", tool)
			}
		})
	}
}

func findActionBranch(t *testing.T, doc map[string]any, action string) map[string]any {
	t.Helper()
	branches, _ := doc["oneOf"].([]any)
	if branches == nil {
		if b, _ := doc["anyOf"].([]any); b != nil {
			branches = b
		}
	}
	if branches == nil {
		branches = []any{doc}
	}
	for _, b := range branches {
		bm, _ := b.(map[string]any)
		props, _ := bm["properties"].(map[string]any)
		act, _ := props["action"].(map[string]any)
		if c, _ := act["const"].(string); c == action {
			return bm
		}
	}
	t.Fatalf("action branch %q not found", action)
	return nil
}

func aliasesContain(def map[string]any, want string) bool {
	raw, ok := def["x-weft-cli-aliases"]
	if !ok {
		return false
	}
	list, _ := raw.([]any)
	for _, v := range list {
		if s, _ := v.(string); s == want {
			return true
		}
	}
	return false
}

func idishKeys(props map[string]any) []string {
	var out []string
	for k := range props {
		if k == "id" || (len(k) >= 3 && k[len(k)-3:] == "_id") {
			out = append(out, k)
		}
	}
	return out
}
