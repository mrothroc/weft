package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// schemaPath returns the path to the committed tasks.json.
func schemaPath(t *testing.T) string {
	t.Helper()
	// Test CWD is the package dir plugins/weft-local/internal/tools/gentaskschema;
	// the committed schema lives three levels up under plugins/weft-local/schemas.
	return filepath.Join("..", "..", "..", "schemas", "tasks.json")
}

func TestRenderIsIdempotent(t *testing.T) {
	data, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	once, err := Render(data)
	if err != nil {
		t.Fatalf("Render (pass 1): %v", err)
	}
	twice, err := Render(once)
	if err != nil {
		t.Fatalf("Render (pass 2): %v", err)
	}
	if !bytes.Equal(once, twice) {
		t.Fatalf("Render is not idempotent: pass 1 (%d bytes) != pass 2 (%d bytes)", len(once), len(twice))
	}
}

func TestPatchStatusEnumsRefusesEmptyLifecycle(t *testing.T) {
	err := patchStatusEnums(&orderedObject{}, "releases", nil, "create")
	if err == nil || err.Error() != "releases: generated lifecycle status set is empty" {
		t.Fatalf("empty lifecycle error = %v, want named refusal", err)
	}
}

func TestRenderProducesValidDraft07(t *testing.T) {
	data, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	out, err := Render(data)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("rendered output is not valid JSON: %v", err)
	}
	if s, _ := doc["$schema"].(string); s != "http://json-schema.org/draft-07/schema#" {
		t.Fatalf("rendered $schema = %q, want draft-07", s)
	}
}

func TestRenderPreservesEmDashAndDoesNotHTMLEscape(t *testing.T) {
	data, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	out, err := Render(data)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	s := string(out)
	// The force-field warning description contains an em-dash; it must
	// survive unescaped.
	if !strings.Contains(s, "—") {
		t.Error("rendered output lost the em-dash (UTF-8 corruption)")
	}
	// With SetEscapeHTML(false), the characters & < > are emitted
	// literally, NOT as the & < > unicode escapes Go's
	// default encoder produces. The schema legitimately contains literal
	// '>' (e.g. ">= 0") and '→', so we assert the absence of the ESCAPED
	// forms.
	escapes := []string{
		"\\u0026", // &
		"\\u003c", // <
		"\\u003e", // >
	}
	for _, escaped := range escapes {
		if strings.Contains(s, escaped) {
			t.Errorf("rendered output contains unicode-escape %q; SetEscapeHTML(false) not applied", escaped)
		}
	}
}

func TestRenderPreservesIntegerMinima(t *testing.T) {
	data, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	out, err := Render(data)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	s := string(out)
	// minimum/maximum must stay integers, not become 0.0 / 100.0.
	if strings.Contains(s, "0.0") || strings.Contains(s, "100.0") {
		t.Errorf("rendered output turned an integer schema value into a float:\n%s", s)
	}
	if !strings.Contains(s, `"minimum": 0`) {
		t.Error("rendered output lost integer minimum:0")
	}
}

func TestRenderAppliesCLIAliasMetadata(t *testing.T) {
	data, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	out, err := Render(data)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("rendered output is not valid JSON: %v", err)
	}

	assertAlias := func(action, property, alias string) {
		t.Helper()
		prop := renderedPropertyForAction(t, doc, action, property)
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

// TestRenderDerivesStatusEnumsFromLifecycle pins the list-filter and update
// status enums to the canonical generated lifecycle set (model.TaskStatuses()).
// This is the anti-drift guard: the MCP discovery schema can never hand-drift
// out of the persisted status set, because the generator overwrites these
// enums from the single source of truth on every `make generate`.
func TestRenderDerivesStatusEnumsFromLifecycle(t *testing.T) {
	data, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	out, err := Render(data)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("rendered output is not valid JSON: %v", err)
	}

	want := model.TaskStatuses()
	for _, action := range []string{"list", "update"} {
		prop := renderedPropertyForAction(t, doc, action, "status")
		rawEnum, ok := prop["enum"].([]any)
		if !ok {
			t.Fatalf("%s.status missing enum array: %#v", action, prop)
		}
		got := make([]string, len(rawEnum))
		for i, v := range rawEnum {
			s, ok := v.(string)
			if !ok {
				t.Fatalf("%s.status enum[%d] is not a string: %#v", action, i, v)
			}
			got[i] = s
		}
		if len(got) != len(want) {
			t.Fatalf("%s.status enum has %d values, want %d (canonical lifecycle)\n got=%v\nwant=%v",
				action, len(got), len(want), got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s.status enum drifted from model.TaskStatuses() at index %d: got %q want %q\n got=%v\nwant=%v",
					action, i, got[i], want[i], got, want)
			}
		}
	}
}

func renderedPropertyForAction(t *testing.T, doc map[string]any, action, property string) map[string]any {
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
