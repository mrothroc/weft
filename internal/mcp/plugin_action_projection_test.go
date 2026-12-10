package mcp

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	hostplugin "wefthq.dev/weft/internal/plugin"
)

// The baseline functions below are copied from origin/main (49115f048).
// They independently project the current fixture declarations, without goldens.
func TestPluginActionDescriptionFlattenedProjectionCompatibility(t *testing.T) {
	root := "../plugin/bundled/staged/weft-local"
	data, err := os.ReadFile(filepath.Join(root, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := hostplugin.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range manifest.Bundle.Tools {
		t.Run(decl.Name, func(t *testing.T) {
			assertBaselineProjection(t, readActionFixture(t, filepath.Join(root, decl.SchemaPath)))
		})
	}
	t.Run("cloud-fixture", func(t *testing.T) {
		assertBaselineProjection(t, readActionFixture(t, "testdata/cloud_action_schema.json"))
	})
}

func assertBaselineProjection(t *testing.T, schema map[string]any) {
	t.Helper()
	before := baselineFlattenPluginSchema(schema)
	after := FlattenPluginSchema(schema)
	delete(after, actionDiscoveryKey)
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("FLATTEN_COMPARISON %s %s %s", t.Name(), beforeJSON, afterJSON)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("flattened projection differs from baseline: before=%s after=%s", beforeJSON, afterJSON)
	}
}

func baselineFlattenPluginSchema(schema map[string]any) map[string]any {
	flat := make(map[string]any, len(schema))
	for k, v := range schema {
		flat[k] = v
	}
	baselinestripTopLevelSchemaCombinators(flat)

	mergedProps := map[string]any{}
	if props, ok := schema["properties"].(map[string]any); ok {
		for name, def := range props {
			if defMap, ok := def.(map[string]any); ok {
				mergedProps[name] = baselinecopyPropDef(defMap)
			} else {
				mergedProps[name] = def
			}
		}
	}

	if branches, ok := schema["oneOf"].([]any); ok {
		for _, branch := range branches {
			branchMap, ok := branch.(map[string]any)
			if !ok {
				continue
			}
			branchProps, ok := branchMap["properties"].(map[string]any)
			if !ok {
				continue
			}
			for name, def := range branchProps {
				if name == "action" {
					// Per-branch action overrides are typically a const value
					// that would shadow the top-level enum. Always prefer the
					// top-level declaration so MCP clients see the full enum.
					continue
				}
				defMap, ok := def.(map[string]any)
				if !ok {
					if _, exists := mergedProps[name]; !exists {
						mergedProps[name] = def
					}
					continue
				}
				existing, exists := mergedProps[name]
				if !exists {
					mergedProps[name] = baselinecopyPropDef(defMap)
					continue
				}
				existingMap, ok := existing.(map[string]any)
				if !ok {
					continue
				}
				baselinemergePropDef(existingMap, defMap)
			}
		}
	}

	if len(mergedProps) > 0 {
		flat["properties"] = mergedProps
	}

	return flat
}

func baselinestripTopLevelSchemaCombinators(schema map[string]any) {
	delete(schema, "oneOf")
	delete(schema, "allOf")
	delete(schema, "anyOf")
}

func baselinecopyPropDef(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		if k == "enum" {
			if vals, ok := v.([]any); ok {
				dup := make([]any, len(vals))
				copy(dup, vals)
				out[k] = dup
				continue
			}
		}
		out[k] = v
	}
	return out
}

func baselinemergePropDef(existing, next map[string]any) {
	for k, v := range next {
		if k == "enum" {
			existing["enum"] = baselineunionEnumValues(existing["enum"], v)
			continue
		}
		prior, hasPrior := existing[k]
		if !hasPrior {
			existing[k] = v
			continue
		}
		if !baselineequalsJSON(prior, v) {
			// Benign first-wins resolution: plugin schemas intentionally
			// reuse property names across oneOf branches with per-branch
			// descriptions. This is a diagnostic, not a warning — log at
			// Debug so it stays out of normal CLI output but remains
			// reachable via WEFT_LOG_LEVEL=DEBUG.
			slog.Debug("plugin schema property declared with conflicting attribute across oneOf branches; keeping first-seen value",
				"attribute", k,
				"first", prior,
				"next", v,
			)
		}
	}
}

func baselineunionEnumValues(existing, next any) []any {
	out := []any{}
	seen := map[string]bool{}
	add := func(vals []any) {
		for _, v := range vals {
			key := baselineenumKey(v)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, v)
		}
	}
	if existingSlice, ok := existing.([]any); ok {
		add(existingSlice)
	}
	if nextSlice, ok := next.([]any); ok {
		add(nextSlice)
	}
	if len(out) == 0 {
		// Neither side was a slice; preserve whichever was non-nil (next wins
		// if both are non-nil non-slice values, matching first-wins for
		// structural attributes).
		if existing != nil {
			return []any{existing}
		}
		if next != nil {
			return []any{next}
		}
	}
	return out
}

func baselineenumKey(v any) string {
	switch x := v.(type) {
	case string:
		return "s:" + x
	case bool:
		if x {
			return "b:true"
		}
		return "b:false"
	default:
		return fmt.Sprintf("v:%v", v)
	}
}

func baselineequalsJSON(a, b any) bool {
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	case nil:
		return b == nil
	}
	return reflect.DeepEqual(a, b)
}

func TestPluginActionDescriptionExtendedProjectionFixtures(t *testing.T) {
	for _, shape := range []string{"anyOf-dispatch", "root-allOf", "branch-allOf"} {
		t.Run(shape, func(t *testing.T) {
			schema := genericActionSchema()
			extra := map[string]any{"properties": map[string]any{"extra": map[string]any{"type": "boolean"}}, "required": []any{"extra"}}
			switch shape {
			case "anyOf-dispatch":
				branch := schema["oneOf"].([]any)[0].(map[string]any)
				branch["properties"].(map[string]any)["extra"] = map[string]any{"type": "boolean"}
				branch["required"] = append(branch["required"].([]any), "extra")
				schema["anyOf"] = schema["oneOf"]
				delete(schema, "oneOf")
			case "root-allOf":
				schema["allOf"] = []any{extra}
			case "branch-allOf":
				schema["oneOf"].([]any)[0].(map[string]any)["allOf"] = []any{extra}
			}
			tool := listedActionTool(t, schema, "Guidance")
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if _, ok := props["extra"]; !ok {
				t.Fatal("required input described but absent from exposed properties")
			}
			if !strings.Contains(tool["description"].(string), "extra:boolean") {
				t.Fatal("fragment requirement missing from description")
			}
		})
	}
}
