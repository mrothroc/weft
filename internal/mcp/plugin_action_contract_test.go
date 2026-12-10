package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

func genericActionSchema() map[string]any {
	return map[string]any{
		"type": "object", "required": []any{"action", "shared"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"open"}},
			"shared": map[string]any{"type": "string"},
			"value":  map[string]any{"type": "number"},
		},
		"oneOf": []any{map[string]any{
			"properties": map[string]any{"action": map[string]any{"const": "open"}},
			"required":   []any{"value"},
		}},
	}
}

func TestRenderPluginActionSignaturesRejectsUnsupportedSchemas(t *testing.T) {
	cases := []struct {
		name, path string
		mutate     func(map[string]any)
	}{
		{"conditional", "/oneOf/0/if", func(s map[string]any) { s["oneOf"].([]any)[0].(map[string]any)["if"] = map[string]any{} }},
		{"reference", "/$ref", func(s map[string]any) { s["$ref"] = "#/definitions/input" }},
		{"negation", "/not", func(s map[string]any) { s["not"] = map[string]any{} }},
		{"dependency", "/dependentRequired", func(s map[string]any) { s["dependentRequired"] = map[string]any{"value": []any{"shared"}} }},
		{"unknown", "/unrecognizedPresence", func(s map[string]any) { s["unrecognizedPresence"] = true }},
		{"required-list", "/required", func(s map[string]any) { s["required"] = []any{false} }},
		{"untyped", "/properties/value", func(s map[string]any) { s["properties"].(map[string]any)["value"] = map[string]any{} }},
		{"property-reference", "/properties/value/$ref", func(s map[string]any) {
			s["properties"].(map[string]any)["value"] = map[string]any{"$ref": "#/definitions/value"}
		}},
		{"conflict", "/oneOf/0/properties/value", func(s map[string]any) {
			s["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any)["value"] = map[string]any{"type": "boolean"}
		}},
		{"value-predicate", "/oneOf/0/anyOf/0/properties", func(s map[string]any) {
			s["oneOf"].([]any)[0].(map[string]any)["anyOf"] = []any{map[string]any{"properties": map[string]any{"value": map[string]any{"const": 1}}}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema := genericActionSchema()
			tc.mutate(schema)
			_, err := PluginToolDescription("Guidance", FlattenPluginSchema(schema))
			var renderErr *SchemaRenderError
			if !errors.As(err, &renderErr) || !strings.Contains(renderErr.Path, tc.path) {
				t.Fatalf("want typed error at %s, got %v", tc.path, err)
			}
		})
	}
}

func TestRenderPluginActionSignaturesRejectsEmptyOrPartialActionSets(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"empty-enum", func(s map[string]any) { s["properties"].(map[string]any)["action"].(map[string]any)["enum"] = []any{} }},
		{"empty-array", func(s map[string]any) { s["oneOf"] = []any{} }},
		{"anonymous", func(s map[string]any) {
			delete(s["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any), "action")
		}},
		{"partial", func(s map[string]any) {
			s["properties"].(map[string]any)["action"].(map[string]any)["enum"] = []any{"open", "close"}
		}},
		{"duplicate", func(s map[string]any) { s["oneOf"] = append(s["oneOf"].([]any), s["oneOf"].([]any)[0]) }},
		{"malformed", func(s map[string]any) { s["oneOf"] = []any{false} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := genericActionSchema()
			tc.mutate(s)
			if _, err := PluginToolDescription("", s); err == nil {
				t.Fatal("degenerate set succeeded")
			}
		})
	}
	plain := map[string]any{"type": "object"}
	if got, err := PluginToolDescription("Plain", plain); err != nil || got != "Plain" {
		t.Fatalf("ordinary tool changed: %q %v", got, err)
	}
}

func TestRenderPluginActionSignaturesRequiredExpressions(t *testing.T) {
	schema := genericActionSchema()
	branch := schema["oneOf"].([]any)[0].(map[string]any)
	branch["allOf"] = []any{map[string]any{"properties": map[string]any{"extra": map[string]any{"type": "boolean"}}, "required": []any{"extra"}}}
	branch["anyOf"] = []any{map[string]any{}, map[string]any{"required": []any{"shared"}}}
	got, err := PluginToolDescription("", schema)
	if err != nil || !strings.Contains(got, "open(extra:boolean,shared:string,value:number,any(()|shared:string))") {
		t.Fatalf("requirements: %s %v", got, err)
	}
	schema["anyOf"] = schema["oneOf"]
	delete(schema, "oneOf")
	branch["properties"].(map[string]any)["action"] = map[string]any{"enum": []string{"open"}}
	got, err = PluginToolDescription("", schema)
	if err != nil || !strings.Contains(got, "open(extra:boolean") {
		t.Fatalf("anyOf dispatch: %s %v", got, err)
	}
}

func TestRenderPluginActionSignaturesTypesAndEnums(t *testing.T) {
	cases := []struct {
		name         string
		root, branch map[string]any
		want         string
	}{
		{"intersection", map[string]any{"type": "number"}, map[string]any{"type": "integer"}, "value:integer"},
		{"enum-subset", map[string]any{"type": "string", "enum": []any{"fast", "safe"}}, map[string]any{"enum": []any{"safe"}}, `value:string{"safe"}`},
		{"union", map[string]any{"type": []string{"string", "null"}}, nil, "value:null|string"},
		{"array or text", map[string]any{"type": []any{"array", "string"}, "items": map[string]any{"type": "string"}}, nil, "value:array|string"},
		{"inferred", map[string]any{"const": true}, nil, "value:boolean{true}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := genericActionSchema()
			s["properties"].(map[string]any)["value"] = tc.root
			if tc.branch != nil {
				s["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any)["value"] = tc.branch
			}
			got, err := PluginToolDescription("", s)
			if err != nil || !strings.Contains(got, tc.want) {
				t.Fatalf("%s %v", got, err)
			}
		})
	}
}

func TestPluginActionDescriptionDeterministicAndImmutable(t *testing.T) {
	schema := readActionFixture(t, "testdata/cloud_action_schema.json")
	before, _ := json.Marshal(schema)
	first, err := PluginToolDescription("Guidance", schema)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(schema)
	if !bytes.Equal(before, after) {
		t.Fatal("source mutated")
	}
	branches := schema["oneOf"].([]any)
	for i, j := 0, len(branches)-1; i < j; i, j = i+1, j-1 {
		branches[i], branches[j] = branches[j], branches[i]
	}
	for _, raw := range branches {
		branch := raw.(map[string]any)
		if req, ok := branch["required"].([]any); ok {
			for i, j := 0, len(req)-1; i < j; i, j = i+1, j-1 {
				req[i], req[j] = req[j], req[i]
			}
		}
	}
	second, err := PluginToolDescription("Guidance", schema)
	if err != nil || first != second {
		t.Fatalf("nondeterministic: %s %v", second, err)
	}
}

func TestPluginActionDescriptionSurvivesRepeatedFlattening(t *testing.T) {
	schema := genericActionSchema()
	first, err := PluginToolDescription("Guidance", schema)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		schema = FlattenPluginSchema(schema)
		got, err := PluginToolDescription("Guidance", schema)
		if err != nil || got != first {
			t.Fatalf("flatten %d: %s %v", i, got, err)
		}
	}
	wire := listedActionTool(t, schema, "Guidance")["inputSchema"].(map[string]any)
	if _, ok := wire[actionDiscoveryKey]; ok {
		t.Fatal("private carrier leaked")
	}
	forged := genericActionSchema()
	forged[actionDiscoveryKey] = map[string]any{"suffix": "fake"}
	if _, err := PluginToolDescription("", forged); err == nil {
		t.Fatal("forged carrier accepted")
	}
}

func TestPluginActionDescriptionDirectDefinitionReportsError(t *testing.T) {
	schema := genericActionSchema()
	schema["if"] = map[string]any{}
	var logs bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prior) })
	def := NewPluginProxyTool("example", "Guidance", schema, nil, "", 0).Definition()
	if !strings.HasPrefix(def.Description, "Guidance\n\nSCHEMA RENDER ERROR:") || !strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Fatalf("silent rendering failure: %s %s", def.Description, logs.String())
	}
}

func TestPluginActionDescriptionBudgets(t *testing.T) {
	for _, base := range []string{strings.Repeat("a", 2048), strings.Repeat("é", 1024)} {
		if _, err := PluginToolDescription(base, genericActionSchema()); err == nil {
			t.Fatal("byte budget ignored")
		}
	}
	schema := genericActionSchema()
	schema["properties"].(map[string]any)["value"] = map[string]any{"type": "string", "enum": []any{strings.Repeat("x", 2048)}}
	if _, err := PluginToolDescription("", schema); err == nil {
		t.Fatal("generated overflow ignored")
	}
	schema = genericActionSchema()
	branch := schema["oneOf"].([]any)[0].(map[string]any)
	var alternatives []any
	for i := 0; i < 129; i++ {
		alternatives = append(alternatives, map[string]any{"required": []any{"value"}})
	}
	branch["anyOf"] = alternatives
	if _, err := PluginToolDescription("", schema); err == nil {
		t.Fatal("branch budget ignored")
	}
	schema = genericActionSchema()
	branch = schema["oneOf"].([]any)[0].(map[string]any)
	for i := 0; i < 34; i++ {
		next := map[string]any{}
		branch["allOf"] = []any{next}
		branch = next
	}
	if _, err := PluginToolDescription("", schema); err == nil {
		t.Fatal("depth budget ignored")
	}
}

func TestPluginActionDescriptionInheritsRootWithoutBranches(t *testing.T) {
	schema := genericActionSchema()
	delete(schema, "oneOf")
	got, err := PluginToolDescription("", schema)
	if err != nil || !strings.Contains(got, "open(shared:string)") {
		t.Fatalf("root-only: %s %v", got, err)
	}
	before := schema["required"]
	FlattenPluginSchema(schema)
	if !reflect.DeepEqual(before, schema["required"]) {
		t.Fatal("root required changed")
	}
}

func TestPluginActionDescriptionBoundaryCases(t *testing.T) {
	t.Run("ordinary alternatives", func(t *testing.T) {
		schema := map[string]any{"oneOf": []any{map[string]any{"properties": map[string]any{"input": map[string]any{"type": "string"}}}}}
		if got, err := PluginToolDescription("Plain", schema); err != nil || got != "Plain" {
			t.Fatalf("%s %v", got, err)
		}
	})
	t.Run("branch-only selector and escaped names", func(t *testing.T) {
		schema := map[string]any{"oneOf": []any{map[string]any{
			"properties": map[string]any{"action": map[string]any{"const": "open|close"}, "input/key": map[string]any{"type": "string"}},
			"required":   []any{"input/key"},
		}}}
		description := actionDescription(t, schema, "Guidance")
		if !strings.Contains(description, `"open|close"("input/key":string)`) {
			t.Fatal(description)
		}
		props := listedActionTool(t, schema, "Guidance")["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if _, ok := props["action"].(map[string]any)["enum"]; !ok {
			t.Fatal("branch selector not exposed")
		}
	})
	t.Run("exact byte ceiling", func(t *testing.T) {
		schema := genericActionSchema()
		suffix, err := PluginToolDescription("", schema)
		if err != nil {
			t.Fatal(err)
		}
		base := strings.Repeat("x", 2048-len(suffix)-2)
		if got, err := PluginToolDescription(base, schema); err != nil || len(got) != 2048 {
			t.Fatalf("ceiling: %d %v", len(got), err)
		}
		if _, err := PluginToolDescription(base+"x", schema); err == nil {
			t.Fatal("overflow accepted")
		}
	})
	t.Run("selector type", func(t *testing.T) {
		schema := genericActionSchema()
		schema["properties"].(map[string]any)["action"].(map[string]any)["type"] = "number"
		if _, err := PluginToolDescription("", schema); err == nil {
			t.Fatal("non-string selector accepted")
		}
	})
	t.Run("enum permutation and conflict", func(t *testing.T) {
		schema := genericActionSchema()
		prop := map[string]any{"type": "string", "enum": []any{"safe", "fast"}}
		schema["properties"].(map[string]any)["value"] = prop
		first, err := PluginToolDescription("", schema)
		if err != nil {
			t.Fatal(err)
		}
		prop["enum"] = []any{"fast", "safe"}
		second, err := PluginToolDescription("", schema)
		if err != nil || first != second {
			t.Fatalf("enum order: %s %v", second, err)
		}
		schema["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any)["value"] = map[string]any{"enum": []any{"unknown"}}
		if _, err := PluginToolDescription("", schema); err == nil {
			t.Fatal("conflicting enum accepted")
		}
	})
}

func TestActionRequirementsValidateNestedAlternatives(t *testing.T) {
	schema := genericActionSchema()
	branch := schema["oneOf"].([]any)[0].(map[string]any)
	for _, name := range []string{"left", "right", "fallback"} {
		schema["properties"].(map[string]any)[name] = map[string]any{"type": "string"}
	}
	nested := map[string]any{"oneOf": []any{
		map[string]any{"required": []any{"left"}},
		map[string]any{"required": []any{"right"}},
	}}
	branch["anyOf"] = []any{nested, map[string]any{"required": []any{"fallback"}}}
	contract, ok := PluginActionRequirements(FlattenPluginSchema(schema), "open")
	if !ok {
		t.Fatal("open requirements missing")
	}
	label := func(name string) string { return name }
	for _, tt := range []struct {
		name   string
		fields []string
		want   string
	}{
		{name: "neither", want: "at least one"},
		{name: "nested_single", fields: []string{"left"}},
		{name: "nested_conflict", fields: []string{"left", "right"}, want: "conflicting"},
		{name: "overlap_with_valid_arm", fields: []string{"left", "right", "fallback"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sources := map[string]string{"shared": "shared", "value": "value"}
			for _, field := range tt.fields {
				sources[field] = field
			}
			err := contract.Validate(label, func(name string) string { return sources[name] })
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("validated %v: got %v, want %q", tt.fields, err, tt.want)
			}
		})
	}
	for _, combo := range []string{"anyOf", "oneOf"} {
		t.Run(combo+"_empty_duplicate_arms", func(t *testing.T) {
			raw := genericActionSchema()
			raw["oneOf"].([]any)[0].(map[string]any)[combo] = []any{map[string]any{}, map[string]any{}}
			requirements, ok := PluginActionRequirements(FlattenPluginSchema(raw), "open")
			if !ok {
				t.Fatal("open requirements missing")
			}
			err := requirements.Validate(label, label)
			if combo == "anyOf" && err != nil || combo == "oneOf" && (err == nil || !strings.Contains(err.Error(), "conflicting")) {
				t.Fatalf("empty duplicate %s arms: %v", combo, err)
			}
		})
	}
}
