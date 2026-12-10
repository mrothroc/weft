package weftlocal

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
)

// Decode a schema-shaped value through the actual registered request type.
func TestParameterSchemaDecode(t *testing.T) {
	types := RegisteredParameterTypes()
	files, err := filepath.Glob("schemas/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("schemas: %v", err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		tool := strings.TrimSuffix(filepath.Base(file), ".json")
		actions, err := paramcontract.Actions(tool, data)
		if err != nil {
			t.Fatal(err)
		}
		for action, props := range actions {
			key := tool + "." + action
			typ, ok := types[key]
			if !ok {
				t.Errorf("%s: missing registered type", key)
				continue
			}
			seen[key] = true
			for name, raw := range props {
				if name == "action" {
					continue
				} // Dispatch consumes the discriminator before typed decoding.
				t.Run(key+"/"+name, func(t *testing.T) {
					schema := raw.(map[string]any)
					kinds, union := schema["type"].([]any)
					if !union {
						kinds = []any{schema["type"]}
					}
					for _, kind := range kinds {
						variant := maps.Clone(schema)
						variant["type"] = kind
						value := schemaDecodeValue(t, variant)
						payload, err := json.Marshal(map[string]any{name: value})
						if err != nil {
							t.Fatal(err)
						}
						target := reflect.New(typ).Interface()
						// Unknown fields must fail rather than silently disappearing.
						decoder := json.NewDecoder(strings.NewReader(string(payload)))
						decoder.DisallowUnknownFields()
						if err := decoder.Decode(target); err != nil {
							t.Errorf("%s cannot decode schema type %v: %v", name, kind, err)
						}
					}
				})
			}
		}
	}
	for key := range types {
		if !seen[key] {
			t.Errorf("%s: registered action has no schema", key)
		}
	}
}

func schemaDecodeValue(t *testing.T, s map[string]any) any {
	t.Helper()
	if v, ok := s["const"]; ok {
		return v
	}
	if values, ok := s["enum"].([]any); ok && len(values) > 0 {
		return values[0]
	}
	switch s["type"] {
	case "string":
		return "2026-11-03T00:00:00Z"
	case "integer":
		return 1
	case "number":
		return 1
	case "boolean":
		return true
	case "array":
		if item, ok := s["items"].(map[string]any); ok {
			return []any{schemaDecodeValue(t, item)}
		}
		return []any{"sample"}
	case "object":
		out := map[string]any{}
		if props, ok := s["properties"].(map[string]any); ok {
			for name, raw := range props {
				out[name] = schemaDecodeValue(t, raw.(map[string]any))
			}
		}
		return out
	case nil:
		return nil
	default:
		t.Fatalf("unsupported schema type %v", s["type"])
		return nil
	}
}
