package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
)

func TestDecisionAlternativesInPluginDefinition(t *testing.T) {
	for _, tool := range []string{"decisions", "knowledge"} {
		t.Run(tool, func(t *testing.T) {
			path := filepath.Join("../plugin/bundled/staged/weft-local/schemas", tool+".json")
			schema := readActionFixture(t, path)
			definition := NewPluginProxyTool(tool, "", schema, nil, tool, 0).Definition()
			if strings.Contains(definition.Description, "SCHEMA RENDER ERROR") {
				t.Fatal(definition.Description)
			}
			// Decode just the property at issue, since other properties use scalar types.
			var input struct{ Properties map[string]json.RawMessage }
			if err := json.Unmarshal(definition.RawInputSchema, &input); err != nil {
				t.Fatal(err)
			}
			var alternatives struct {
				Type  []string
				Items struct{ Type string }
			}
			if err := json.Unmarshal(input.Properties["alternatives"], &alternatives); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(alternatives.Type, []string{"array", "string"}) || alternatives.Items.Type != "string" {
				t.Fatalf("advertised alternatives = %+v", alternatives)
			}
		})
	}
}

func TestFlattenPluginSchema_ExportedMatchesUnexported(t *testing.T) {
	src := map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"status", "echo"}},
		},
		"oneOf": []any{
			map[string]any{
				"properties": map[string]any{
					"action":  map[string]any{"const": "status"},
					"verbose": map[string]any{"type": "boolean"},
				},
				"required": []any{"action"},
			},
			map[string]any{
				"properties": map[string]any{
					"action":  map[string]any{"const": "echo"},
					"message": map[string]any{"type": "string"},
				},
				"required": []any{"action", "message"},
			},
		},
	}

	exported := FlattenPluginSchema(src)
	unexported := flattenPluginSchema(src)
	if !reflect.DeepEqual(exported, unexported) {
		t.Fatalf("FlattenPluginSchema != flattenPluginSchema\nexported: %#v\nunexported: %#v", exported, unexported)
	}
}

// TestFlattenOneOfPropertiesIntoTopLevel verifies that schemas declared with
// per-action oneOf branches surface every conditionally-allowed property at the
// top level. MCP clients (Claude Code in particular) only display the
// top-level properties map when introspecting tool schemas, so any field hidden
// inside oneOf becomes invisible to the agent and is stripped from the request.
//
// This test pins the contract for plugins/weft-local/schemas/*.json: after
// flattening, the InputSchema.Properties map must contain the union of all
// fields declared across the action enum, the action enum itself must be
// preserved, the top-level required list must remain unchanged, and top-level
// combinators must not be emitted.
func TestFlattenOneOfPropertiesIntoTopLevel(t *testing.T) {
	// A minimal schema that mirrors the shape used by the weft-local plugin:
	// a single top-level "action" property plus per-action conditional
	// branches that introduce extra fields.
	src := map[string]any{
		"$schema":  "http://json-schema.org/draft-07/schema#",
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"description": "Operation to perform",
				"enum":        []any{"create", "search"},
			},
		},
		"oneOf": []any{
			map[string]any{
				"properties": map[string]any{
					"action": map[string]any{"const": "create"},
					"title": map[string]any{
						"type":        "string",
						"description": "Decision title",
					},
				},
				"required": []any{"action", "title"},
			},
			map[string]any{
				"properties": map[string]any{
					"action": map[string]any{"const": "search"},
					"query": map[string]any{
						"type":        "string",
						"description": "Search query",
					},
				},
				"required": []any{"action", "query"},
			},
		},
	}

	flat := flattenPluginSchema(src)

	props, ok := flat["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected flattened properties to be a map, got %T", flat["properties"])
	}

	for _, want := range []string{"action", "title", "query"} {
		if _, ok := props[want]; !ok {
			t.Errorf("flattened schema missing property %q (got keys: %v)", want, mapKeys(props))
		}
	}

	// The action property must keep its enum; it must NOT be replaced by a
	// per-branch const value.
	actionProp, ok := props["action"].(map[string]any)
	if !ok {
		t.Fatalf("expected action property to be a map, got %T", props["action"])
	}
	if _, hasConst := actionProp["const"]; hasConst {
		t.Errorf("action property should not carry a per-branch const after flattening: %v", actionProp)
	}
	enum, ok := actionProp["enum"].([]any)
	if !ok || len(enum) != 2 {
		t.Errorf("action property should keep its 2-value enum, got %v", actionProp["enum"])
	}

	// Top-level required must remain unchanged (just "action") — per-action
	// required fields from branch schemas must not be promoted.
	req, ok := flat["required"].([]any)
	if !ok || len(req) != 1 || req[0] != "action" {
		t.Errorf("top-level required should remain [\"action\"], got %v", flat["required"])
	}

	assertNoTopLevelCombinators(t, flat)
}

func TestActionSchemasByNameBuildsActionScopedSchemas(t *testing.T) {
	src := map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": []any{"create", "update"},
			},
		},
		"oneOf": []any{
			map[string]any{
				"properties": map[string]any{
					"action":     map[string]any{"const": "create"},
					"release_id": map[string]any{"type": "string"},
				},
				"required": []any{"action"},
			},
			map[string]any{
				"properties": map[string]any{
					"action":     map[string]any{"const": "update"},
					"id":         map[string]any{"type": "string"},
					"release_id": map[string]any{"type": "string"},
					"update_fields": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"release_id": map[string]any{"type": "string"},
						},
					},
				},
				"required": []any{"action", "id"},
			},
		},
	}

	byAction := ActionSchemasByName(src)
	if len(byAction) != 2 {
		t.Fatalf("got %d action schemas, want 2: %#v", len(byAction), byAction)
	}

	createProps := byAction["create"]["properties"].(map[string]any)
	if _, ok := createProps["release_id"]; !ok {
		t.Fatalf("create schema missing release_id: %#v", createProps)
	}
	if _, ok := createProps["update_fields"]; ok {
		t.Fatalf("create schema should not inherit update_fields: %#v", createProps)
	}

	updateProps := byAction["update"]["properties"].(map[string]any)
	if _, ok := updateProps["update_fields"]; !ok {
		t.Fatalf("update schema missing update_fields: %#v", updateProps)
	}
	req := byAction["update"]["required"].([]any)
	if !reflect.DeepEqual(req, []any{"action", "id"}) {
		t.Fatalf("update required = %#v, want [action id]", req)
	}
	assertNoTopLevelCombinators(t, byAction["update"])
}

// TestPluginProxyToolDefinitionStripsTopLevelCombinators is the regression
// guard for clients that reject top-level JSON-Schema combinators in
// inputSchema. Nested combinators inside property schemas must remain intact.
func TestPluginProxyToolDefinitionStripsTopLevelCombinators(t *testing.T) {
	rawSchema := []byte(`{
		"type": "object",
		"required": ["action"],
		"properties": {
			"action": {"type": "string", "enum": ["create"]},
			"mode": {
				"anyOf": [
					{"type": "string", "enum": ["fast"]},
					{"type": "string", "enum": ["safe"]}
				]
			}
		},
		"oneOf": [
			{"properties": {"action": {"const": "create"}, "title": {"type": "string"}}, "required": ["action", "title"]}
		],
		"allOf": [{"required": ["action"]}],
		"anyOf": [{"required": ["action"]}]
	}`)

	var schema map[string]any
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("unmarshal raw schema: %v", err)
	}

	tool := NewPluginProxyTool("projects", "Projects", schema, nil, "tools", 0)
	def := tool.Definition()

	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal emitted schema: %v", err)
	}

	assertNoTopLevelCombinators(t, emitted)

	props := emitted["properties"].(map[string]any)
	if _, ok := props["title"]; !ok {
		t.Fatalf("expected oneOf branch property to be flattened into properties, got keys: %v", mapKeys(props))
	}
	mode := props["mode"].(map[string]any)
	if _, ok := mode["anyOf"]; !ok {
		t.Fatalf("nested anyOf inside a property should be preserved, got %v", mode)
	}
}

// TestPluginProxyToolDefinitionEmitsAllProperties guards the integration:
// PluginProxyTool.Definition() must surface every property declared in any
// oneOf branch on the wire so Claude Code's tool list shows the full input
// surface. The proxy emits via RawInputSchema, so we inspect the raw JSON
// payload rather than InputSchema.Properties.
func TestPluginProxyToolDefinitionEmitsAllProperties(t *testing.T) {
	rawSchema := []byte(`{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"required": ["action"],
		"properties": {
			"action": {
				"type": "string",
				"description": "Operation to perform",
				"enum": ["decide", "search"]
			}
		},
		"oneOf": [
			{
				"properties": {
					"action": {"const": "decide"},
					"project_id": {"type": "string"},
					"title": {"type": "string"},
					"rationale": {"type": "string"}
				},
				"required": ["action", "project_id", "title", "rationale"]
			},
			{
				"properties": {
					"action": {"const": "search"},
					"query": {"type": "string"}
				},
				"required": ["action", "query"]
			}
		]
	}`)

	var schema map[string]any
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("unmarshal raw schema: %v", err)
	}

	tool := NewPluginProxyTool("knowledge", "Knowledge graph", schema, nil, "tools", 0)
	def := tool.Definition()

	if len(def.RawInputSchema) == 0 {
		t.Fatal("expected RawInputSchema to be populated")
	}

	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal emitted schema: %v", err)
	}

	props, ok := emitted["properties"].(map[string]any)
	if !ok {
		t.Fatalf("emitted schema missing top-level properties map: %v", emitted)
	}
	for _, want := range []string{"action", "project_id", "title", "rationale", "query"} {
		if _, ok := props[want]; !ok {
			t.Errorf("emitted schema missing property %q (got keys: %v)", want, mapKeys(props))
		}
	}

	assertNoTopLevelCombinators(t, emitted)
}

// TestFilteredDefinitionByCapabilities_RawSchemaActionEnum guards that
// capability gating still narrows the action enum when the underlying tool
// emits its schema via RawInputSchema (the path PluginProxyTool now uses).
// Without this, plugin-backed action-dispatch tools would advertise actions
// whose required capabilities aren't registered, defeating gating.
func TestFilteredDefinitionByCapabilities_RawSchemaActionEnum(t *testing.T) {
	rawSchema := []byte(`{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"required": ["action"],
		"properties": {
			"action": {
				"type": "string",
				"description": "Operation to perform",
				"enum": ["review", "status"]
			}
		},
		"oneOf": [
			{"properties": {"action": {"const": "review"}}, "required": ["action"]},
			{"properties": {"action": {"const": "status"}}, "required": ["action"]}
		]
	}`)

	var schema map[string]any
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("unmarshal raw schema: %v", err)
	}

	// All code.* actions require the review:code capability per the shipping
	// manifest. Filter against an empty registry — every action should be
	// stripped from the enum. (knowledge.* used to be the example here; it is
	// now always-available, so code.* is the gated tool that exercises this.)
	tool := NewPluginProxyTool("code", "Code review", schema, nil, "tools", 0)
	def := FilteredDefinitionByCapabilities(tool, capabilityRegistryWithout())

	if len(def.RawInputSchema) == 0 {
		t.Fatal("expected RawInputSchema to be preserved through filtering")
	}

	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal emitted schema: %v", err)
	}

	props := emitted["properties"].(map[string]any)
	actionProp := props["action"].(map[string]any)
	enum, _ := actionProp["enum"].([]any)
	if len(enum) != 0 {
		t.Errorf("expected action enum to be filtered to empty when review:code is missing, got %v", enum)
	}

	assertNoTopLevelCombinators(t, emitted)
}

func capabilityRegistryWithout() *capability.Registry {
	return capability.New()
}

// TestPluginProxyToolWireFormatExposesAllProperties is the end-to-end guard
// for this fix: marshal a PluginProxyTool through gomcp.Tool's MarshalJSON
// and assert every per-action property declared in oneOf is present in the
// emitted top-level inputSchema.properties map. This is exactly the shape
// MCP clients (Claude Code, opencode, Cursor, Codex, Gemini CLI) parse to
// build their tool surface.
func TestPluginProxyToolWireFormatExposesAllProperties(t *testing.T) {
	rawSchema := []byte(`{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"required": ["action"],
		"properties": {
			"action": {
				"type": "string",
				"description": "Operation to perform",
				"enum": ["decide", "search", "relate"]
			}
		},
		"oneOf": [
			{"properties": {"action": {"const": "decide"}, "project_id": {"type": "string"}, "title": {"type": "string"}, "rationale": {"type": "string"}, "decided_by": {"type": "string", "enum": ["human", "agent"]}}, "required": ["action", "project_id", "title", "rationale", "decided_by"]},
			{"properties": {"action": {"const": "search"}, "query": {"type": "string"}, "limit": {"type": "number"}}, "required": ["action", "query"]},
			{"properties": {"action": {"const": "relate"}, "source_id": {"type": "string"}, "target_id": {"type": "string"}, "relation_type": {"type": "string"}}, "required": ["action", "source_id", "target_id", "relation_type"]}
		]
	}`)

	var schema map[string]any
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("unmarshal raw schema: %v", err)
	}

	tool := NewPluginProxyTool("knowledge", "Knowledge graph", schema, nil, "tools", 0)

	// Marshal exactly the way mcp-go's tools/list handler does: hand the
	// gomcp.Tool struct to json.Marshal and let Tool.MarshalJSON drive the
	// inputSchema selection (RawInputSchema vs structured InputSchema).
	emittedTool := tool.Definition()
	wire, err := json.Marshal(emittedTool)
	if err != nil {
		t.Fatalf("marshal emitted tool: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(wire, &parsed); err != nil {
		t.Fatalf("unmarshal wire payload: %v", err)
	}

	inputSchema, ok := parsed["inputSchema"].(map[string]any)
	if !ok {
		t.Fatalf("emitted tool missing inputSchema: %s", string(wire))
	}
	props, ok := inputSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("emitted inputSchema missing properties: %v", inputSchema)
	}

	wantProps := []string{
		"action", "project_id", "title", "rationale", "decided_by",
		"query", "limit",
		"source_id", "target_id", "relation_type",
	}
	for _, want := range wantProps {
		if _, ok := props[want]; !ok {
			t.Errorf("wire-format inputSchema missing property %q (got keys: %v)", want, mapKeys(props))
		}
	}
}

// TestFlattenOneOfMergesEnumUnion guards that when a property declares a
// different enum across oneOf branches (e.g. releases.status only includes
// "archived" in the list branch), the top-level flattened property exposes
// the union of every branch's enum. Without this, clients would either
// over-advertise or hide values depending on iteration order.
func TestFlattenOneOfMergesEnumUnion(t *testing.T) {
	src := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": []any{"list", "create", "update"},
			},
		},
		"oneOf": []any{
			map[string]any{
				"properties": map[string]any{
					"action": map[string]any{"const": "list"},
					"status": map[string]any{
						"type": "string",
						"enum": []any{"draft", "active", "archived"},
					},
				},
				"required": []any{"action"},
			},
			map[string]any{
				"properties": map[string]any{
					"action": map[string]any{"const": "create"},
					"status": map[string]any{
						"type": "string",
						"enum": []any{"draft", "active"},
					},
				},
				"required": []any{"action"},
			},
		},
	}

	flat := flattenPluginSchema(src)
	props := flat["properties"].(map[string]any)
	statusProp := props["status"].(map[string]any)
	enum, _ := statusProp["enum"].([]any)

	want := map[string]bool{"draft": true, "active": true, "archived": true}
	got := map[string]bool{}
	for _, v := range enum {
		got[v.(string)] = true
	}
	for k := range want {
		if !got[k] {
			t.Errorf("merged status enum missing %q (got %v)", k, enum)
		}
	}
	if len(enum) != 3 {
		t.Errorf("expected 3 unioned enum values, got %d (%v)", len(enum), enum)
	}

	// The plugin's source schema must not be mutated by the merge.
	srcStatus := src["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any)["status"].(map[string]any)
	srcEnum := srcStatus["enum"].([]any)
	if len(srcEnum) != 3 {
		t.Errorf("merge mutated plugin source enum: got %v", srcEnum)
	}
}

// TestFilteredDefinitionByCapabilities_DropsTopLevelCombinatorsWhenAllActionsFiltered
// guards that raw schema filtering keeps enum gating but never re-emits
// top-level combinators.
func TestFilteredDefinitionByCapabilities_DropsTopLevelCombinatorsWhenAllActionsFiltered(t *testing.T) {
	rawSchema := []byte(`{
		"type": "object",
		"required": ["action"],
		"properties": {
			"action": {
				"type": "string",
				"enum": ["review", "status"]
			}
		},
		"oneOf": [
			{"properties": {"action": {"const": "review"}, "code_files": {"type": "string"}}, "required": ["action", "code_files"]},
			{"properties": {"action": {"const": "status"}, "session_id": {"type": "string"}}, "required": ["action", "session_id"]}
		],
		"allOf": [{"required": ["action"]}],
		"anyOf": [{"required": ["action"]}]
	}`)

	tool := staticRawTool{name: "code", raw: rawSchema}
	def := FilteredDefinitionByCapabilities(tool, capabilityRegistryWithout())

	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal emitted: %v", err)
	}

	// All code.* actions require review:code, which isn't registered, so the
	// visible enum should be empty.
	props := emitted["properties"].(map[string]any)
	actionProp := props["action"].(map[string]any)
	enum, _ := actionProp["enum"].([]any)
	if len(enum) != 0 {
		t.Errorf("expected action enum to be filtered to empty when no actions remain, got %v", enum)
	}
	assertNoTopLevelCombinators(t, emitted)
}

// TestFilteredDefinitionByCapabilities_KeepsAllowedActionEnumWithoutCombinators
// guards the partial-filter case: allowed actions stay visible in the action
// enum, while top-level combinators are still omitted from the emitted schema.
func TestFilteredDefinitionByCapabilities_KeepsAllowedActionEnumWithoutCombinators(t *testing.T) {
	rawSchema := []byte(`{
		"type": "object",
		"required": ["action"],
		"properties": {
			"action": {
				"type": "string",
				"enum": ["list", "review"]
			}
		},
		"oneOf": [
			{"properties": {"action": {"const": "list"}}, "required": ["action"]},
			{"properties": {"action": {"const": "review"}, "code_files": {"type": "string"}}, "required": ["action", "code_files"]}
		]
	}`)

	// Use the manifest entry for code: code.review requires review:code.
	// "list" is unknown to the manifest and should be kept by default.
	tool := staticRawTool{name: "code", raw: rawSchema}
	def := FilteredDefinitionByCapabilities(tool, capabilityRegistryWithout())

	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal emitted: %v", err)
	}

	props := emitted["properties"].(map[string]any)
	actionProp := props["action"].(map[string]any)
	enum, _ := actionProp["enum"].([]any)
	if len(enum) != 1 || enum[0] != "list" {
		t.Fatalf("expected filtered enum to keep only list, got %v", enum)
	}
	assertNoTopLevelCombinators(t, emitted)
}

func TestFilteredDefinitionByCapabilities_StripsRawCombinatorsWithoutActionEnum(t *testing.T) {
	rawSchema := []byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string"}
		},
		"oneOf": [{"required": ["name"]}],
		"allOf": [{"type": "object"}],
		"anyOf": [{"required": ["name"]}]
	}`)

	tool := staticRawTool{name: "plain", raw: rawSchema}
	def := FilteredDefinitionByCapabilities(tool, capabilityRegistryWithout())

	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal emitted: %v", err)
	}

	assertNoTopLevelCombinators(t, emitted)
	props := emitted["properties"].(map[string]any)
	if _, ok := props["name"]; !ok {
		t.Fatalf("expected existing properties to remain, got keys: %v", mapKeys(props))
	}
}

type staticRawTool struct {
	name string
	raw  []byte
}

func (t staticRawTool) Definition() gomcp.Tool {
	return gomcp.Tool{
		Name:           t.name,
		Description:    t.name,
		RawInputSchema: t.raw,
	}
}

func (t staticRawTool) Handle(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return nil, nil
}

func assertNoTopLevelCombinators(t *testing.T, schema map[string]any) {
	t.Helper()
	for _, key := range []string{"oneOf", "allOf", "anyOf"} {
		if _, ok := schema[key]; ok {
			t.Fatalf("top-level %s should not be emitted: %v", key, schema[key])
		}
	}
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
