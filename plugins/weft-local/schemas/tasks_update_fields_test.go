package schemas_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/taskschema"
)

// loadTasksSchema reads the on-disk tasks.json (not the embedded copy) so
// the assertions verify the committed, generated artifact directly.
func loadTasksSchema(t *testing.T) map[string]any {
	t.Helper()
	path := filepath.Join(schemasDir(t), "tasks.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse tasks.json: %v", err)
	}
	return doc
}

// updateFieldsForAction walks the oneOf array and returns the
// update_fields object for the entry whose action const matches.
func updateFieldsForAction(t *testing.T, doc map[string]any, action string) map[string]any {
	t.Helper()
	oneOf, ok := doc["oneOf"].([]any)
	if !ok {
		t.Fatal("tasks.json missing oneOf array")
	}
	for _, raw := range oneOf {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		props, ok := entry["properties"].(map[string]any)
		if !ok {
			continue
		}
		actionProp, ok := props["action"].(map[string]any)
		if !ok {
			continue
		}
		if c, _ := actionProp["const"].(string); c != action {
			continue
		}
		uf, ok := props["update_fields"].(map[string]any)
		if !ok {
			t.Fatalf("action %q has no update_fields object", action)
		}
		return uf
	}
	t.Fatalf("no oneOf entry for action %q", action)
	return nil
}

func propertyKeys(t *testing.T, uf map[string]any) []string {
	t.Helper()
	props, ok := uf["properties"].(map[string]any)
	if !ok {
		t.Fatal("update_fields missing properties object")
	}
	out := make([]string, 0, len(props))
	for k := range props {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// TestTasksSchemaUpdateFieldsMatchSource asserts the committed tasks.json
// declares update_fields property sets that exactly match the single
// source (taskschema.SupportedUpdateFields). This is the schema-truth guard:
// it fails if tasks.json is hand-edited away from the source or the
// source changes without regenerating.
func TestTasksSchemaUpdateFieldsMatchSource(t *testing.T) {
	doc := loadTasksSchema(t)

	t.Run("update action == single-task source set", func(t *testing.T) {
		uf := updateFieldsForAction(t, doc, "update")
		got := propertyKeys(t, uf)
		want := sorted(taskschema.SingleTaskUpdateFieldNames())
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("update.update_fields keys = %v, want %v", got, want)
		}
		if ap, _ := uf["additionalProperties"].(bool); ap {
			t.Fatal("update.update_fields must keep additionalProperties:false")
		}
	})

	t.Run("batch action == batch subset", func(t *testing.T) {
		uf := updateFieldsForAction(t, doc, "batch")
		got := propertyKeys(t, uf)
		want := sorted(taskschema.BatchUpdateFieldNames())
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("batch.update_fields keys = %v, want %v", got, want)
		}
		props, _ := uf["properties"].(map[string]any)
		if _, hasStatus := props["status"]; !hasStatus {
			t.Fatal("batch.update_fields must advertise audited status changes")
		}
		if ap, _ := uf["additionalProperties"].(bool); ap {
			t.Fatal("batch.update_fields must keep additionalProperties:false")
		}
	})
}

func TestTasksSchemaCarriesCLIAliasMetadata(t *testing.T) {
	doc := loadTasksSchema(t)

	assertAlias := func(action, property, alias string) {
		t.Helper()
		prop := taskPropertyForAction(t, doc, action, property)
		aliases, ok := prop["x-weft-cli-aliases"].([]any)
		if !ok {
			t.Fatalf("%s.%s missing x-weft-cli-aliases: %#v", action, property, prop)
		}
		for _, got := range aliases {
			if got == alias {
				return
			}
		}
		t.Fatalf("%s.%s aliases = %#v, want %q", action, property, aliases, alias)
	}

	assertAlias("add_dep", "task_id", "id")
	assertAlias("remove_dep", "dependency_id", "id")
}

func taskPropertyForAction(t *testing.T, doc map[string]any, action, property string) map[string]any {
	t.Helper()
	oneOf, ok := doc["oneOf"].([]any)
	if !ok {
		t.Fatal("tasks.json missing oneOf array")
	}
	for _, raw := range oneOf {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		props, ok := entry["properties"].(map[string]any)
		if !ok {
			continue
		}
		actionProp, ok := props["action"].(map[string]any)
		if !ok {
			continue
		}
		if c, _ := actionProp["const"].(string); c != action {
			continue
		}
		prop, ok := props[property].(map[string]any)
		if !ok {
			t.Fatalf("%s.%s missing or wrong type: %#v", action, property, props[property])
		}
		return prop
	}
	t.Fatalf("no oneOf entry for action %q", action)
	return nil
}
