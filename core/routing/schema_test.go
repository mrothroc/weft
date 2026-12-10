package routing

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// fixtureBasicOneOf is the same three-action shape the e2e MCP-contract test
// expects to flatten cleanly. Keeping it inline (not loaded from disk) makes
// the unit test self-contained.
var fixtureBasicOneOf = SchemaSource([]byte(`{
    "type": "object",
    "description": "Manage projects",
    "required": ["action"],
    "properties": {
        "action": {"type": "string", "description": "Operation", "enum": ["list", "get", "create"]}
    },
    "oneOf": [
        {
            "properties": {
                "action": {"const": "list"},
                "status": {"type": "string", "description": "Filter by status", "enum": ["active", "archived"]},
                "limit": {"type": "number", "description": "Max items to return"}
            },
            "required": ["action"]
        },
        {
            "properties": {
                "action": {"const": "get"},
                "id": {"type": "string", "description": "Project ID"}
            },
            "required": ["action", "id"]
        },
        {
            "properties": {
                "action": {"const": "create"},
                "name": {"type": "string", "description": "Project name"},
                "description": {"type": "string", "description": "Project description"}
            },
            "required": ["action", "name"]
        }
    ]
}`))

// TestFlatten_EmptySchema documents the schemaless-Route path: nil source
// returns (nil, nil) cleanly so a Route with no Schema may still register.
func TestFlatten_EmptySchema(t *testing.T) {
	got, err := Flatten(nil)
	if err != nil {
		t.Fatalf("Flatten(nil) error: %v", err)
	}
	if got != nil {
		t.Errorf("Flatten(nil) returned %+v, want nil", got)
	}
}

// TestFlatten_BasicOneOf is the headline schema-flattening test. It encodes
// every invariant the contract promises:
//
//  1. Published has type:object.
//  2. Published has NO top-level oneOf / allOf / anyOf (Anthropic invariant
//     from test/e2e/mcp/mcp_contract_test.go).
//  3. Every per-action property from the source oneOf branches surfaces at
//     the top level of Published.properties.
//  4. The top-level action property's enum lists every discovered action const.
//  5. PerAction["create"] matches the variant's required minus "action".
//  6. Actions slice is sorted alphabetically.
func TestFlatten_BasicOneOf(t *testing.T) {
	got, err := Flatten(fixtureBasicOneOf)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	if got == nil {
		t.Fatal("Flatten returned nil")
	}

	// Invariant 6: sorted Actions.
	if want := []string{"create", "get", "list"}; !reflect.DeepEqual(got.Actions, want) {
		t.Errorf("Actions = %v, want %v", got.Actions, want)
	}

	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}

	// Invariant 1: type:object.
	if published["type"] != "object" {
		t.Errorf("Published.type = %v, want object", published["type"])
	}

	// Invariant 2: no top-level combinators.
	for _, kw := range []string{"oneOf", "allOf", "anyOf"} {
		if _, ok := published[kw]; ok {
			t.Errorf("Published contains top-level %q; Anthropic invariant violated", kw)
		}
	}

	props, ok := published["properties"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties is %T, want map", published["properties"])
	}

	// Invariant 3: every per-action property surfaced at the top level.
	for _, want := range []string{"status", "limit", "id", "name", "description"} {
		if _, ok := props[want]; !ok {
			t.Errorf("Published.properties missing %q; got %v", want, sortedKeys(props))
		}
	}

	// Invariant 4: action.enum lists every discovered const.
	actionProp, ok := props["action"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties.action is %T, want map", props["action"])
	}
	enumRaw, ok := actionProp["enum"].([]any)
	if !ok {
		t.Fatalf("action.enum is %T, want []any", actionProp["enum"])
	}
	enum := make([]string, 0, len(enumRaw))
	for _, v := range enumRaw {
		enum = append(enum, v.(string))
	}
	sort.Strings(enum)
	if want := []string{"create", "get", "list"}; !reflect.DeepEqual(enum, want) {
		t.Errorf("action.enum = %v, want %v", enum, want)
	}

	// Action description must round-trip from the source top-level.
	if got, want := actionProp["description"], "Operation"; got != want {
		t.Errorf("action.description = %v, want %q", got, want)
	}

	// Invariant 5: PerAction["create"] required = ["name"] (action stripped).
	createParams, ok := got.PerAction["create"]
	if !ok {
		t.Fatal("PerAction missing 'create'")
	}
	if want := []string{"name"}; !reflect.DeepEqual(createParams.Required, want) {
		t.Errorf("PerAction[create].Required = %v, want %v", createParams.Required, want)
	}

	// And the per-action params shape: 'name' (required) + 'description' (optional).
	gotByName := map[string]ParamDef{}
	for _, p := range createParams.Properties {
		gotByName[p.Name] = p
	}
	if nameP, ok := gotByName["name"]; !ok {
		t.Error("PerAction[create].Properties missing 'name'")
	} else if !nameP.Required {
		t.Errorf("PerAction[create].name.Required = false, want true")
	}
	if descP, ok := gotByName["description"]; !ok {
		t.Error("PerAction[create].Properties missing 'description'")
	} else if descP.Required {
		t.Errorf("PerAction[create].description.Required = true, want false")
	}
}

// TestFlatten_TopLevelPropertiesPreserved confirms a property declared at
// top level (outside any oneOf branch) survives flattening. This is the
// "shared filter" pattern — e.g. a global `verbose` flag.
func TestFlatten_TopLevelPropertiesPreserved(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {
            "action": {"type": "string"},
            "verbose": {"type": "boolean", "description": "verbose output"}
        },
        "oneOf": [
            {"properties": {"action": {"const": "list"}}, "required": ["action"]}
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	var published map[string]any
	_ = json.Unmarshal(got.Published, &published)
	props := published["properties"].(map[string]any)
	if _, ok := props["verbose"]; !ok {
		t.Errorf("Published.properties missing top-level 'verbose'; got %v", sortedKeys(props))
	}
}

// TestFlatten_TypeConflict_ReturnsError asserts the Register-time guard: two
// oneOf branches that declare the same property with conflicting types fail
// loudly, naming the property and both branches.
func TestFlatten_TypeConflict_ReturnsError(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {
                "properties": {"action": {"const": "list"}, "id": {"type": "string"}},
                "required": ["action"]
            },
            {
                "properties": {"action": {"const": "get"}, "id": {"type": "number"}},
                "required": ["action"]
            }
        ]
    }`))
	_, err := Flatten(src)
	if err == nil {
		t.Fatal("expected error for conflicting property types, got nil")
	}
	msg := err.Error()
	if !strings.Contains(msg, "\"id\"") {
		t.Errorf("error message %q must name the conflicting property", msg)
	}
	if !strings.Contains(msg, "string") || !strings.Contains(msg, "number") {
		t.Errorf("error message %q must name both conflicting types", msg)
	}
}

// TestFlatten_TypeUpgrade_FromLaterBranch verifies that when a property is
// first declared without a type (e.g. description-only in an earlier branch
// or a top-level shared field) and a later oneOf branch declares the same
// property WITH a real type, the flattened published schema adopts the
// typed definition. Regression: publishedPropType was locked on first
// encounter and never upgraded, breaking MCP discovery clients that require
// typed properties.
func TestFlatten_TypeUpgrade_FromLaterBranch(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {
                "properties": {
                    "action": {"const": "list"},
                    "filter": {"description": "filter expression"}
                },
                "required": ["action"]
            },
            {
                "properties": {
                    "action": {"const": "get"},
                    "filter": {"type": "string", "description": "filter expression"}
                },
                "required": ["action"]
            }
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}
	props, ok := published["properties"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties is %T, want map", published["properties"])
	}
	filterProp, ok := props["filter"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties.filter is %T, want map", props["filter"])
	}
	if got, want := filterProp["type"], "string"; got != want {
		t.Errorf("filter.type = %v, want %q (must be upgraded from later branch)", got, want)
	}
}

// TestFlatten_TopLevelRequired_OnlyAcrossEveryBranch confirms the top-level
// "required" list contains only properties that are required across every
// oneOf branch. A property required in some branches but optional in others
// must be top-level optional (its per-branch requirement is preserved in
// PerAction).
func TestFlatten_TopLevelRequired_OnlyAcrossEveryBranch(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {
                "properties": {
                    "action": {"const": "list"},
                    "filter": {"type": "string"}
                },
                "required": ["action", "filter"]
            },
            {
                "properties": {
                    "action": {"const": "get"},
                    "filter": {"type": "string"}
                },
                "required": ["action"]
            }
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	var published map[string]any
	_ = json.Unmarshal(got.Published, &published)
	reqRaw, _ := published["required"].([]any)
	req := make([]string, 0, len(reqRaw))
	for _, r := range reqRaw {
		req = append(req, r.(string))
	}
	sort.Strings(req)
	// 'action' is required in every branch; 'filter' only in one — must NOT
	// appear at top-level required.
	if want := []string{"action"}; !reflect.DeepEqual(req, want) {
		t.Errorf("Published.required = %v, want %v ('filter' is required only in one branch)", req, want)
	}
}

// TestFlatten_TopLevelRequired_ActionLessBranchesIgnored regression-pins an
// earlier fix. The "required across every branch" calculation must
// only count oneOf branches that contribute an action — branches without an
// `action.const` are skipped by ParseSchema and contribute no per-action
// ParamSet, so they must not skew the equality check that surfaces top-level
// required properties.
//
// Bug shape: A mixed schema with one action-bearing branch (declares property
// "name" required) and one action-less branch (no `action.const`). The legacy
// `branchCount++` ran unconditionally, so `requiredCounts["name"]==1` failed
// the `count == branchCount` check (1 != 2), and "name" silently dropped off
// top-level required even though it WAS required in every contributing
// branch. Post-fix branchCount tracks only action-bearing branches (mirroring
// ParseSchema's skip-without-const rule).
func TestFlatten_TopLevelRequired_ActionLessBranchesIgnored(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {
                "properties": {
                    "action": {"const": "create"},
                    "name":   {"type": "string"}
                },
                "required": ["action", "name"]
            },
            {
                "description": "action-less variant — skipped by ParseSchema",
                "properties": {
                    "metadata": {"type": "object"}
                },
                "required": ["metadata"]
            }
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}
	reqRaw, _ := published["required"].([]any)
	req := make([]string, 0, len(reqRaw))
	for _, r := range reqRaw {
		req = append(req, r.(string))
	}
	sort.Strings(req)
	// "name" is required in the only action-bearing branch — the action-less
	// branch must not count toward branchCount so the equality holds.
	want := []string{"action", "name"}
	if !reflect.DeepEqual(req, want) {
		t.Errorf("Published.required = %v, want %v (action-less branch must not skew branchCount)", req, want)
	}
	// The action-less branch's "metadata" property must NOT appear in top-
	// level required — it never contributed to any action and is not in the
	// PerAction set.
	for _, r := range req {
		if r == "metadata" {
			t.Errorf("Published.required contains %q from action-less branch; should be ignored", r)
		}
	}
}

// TestFlatten_TopLevelRequired_MixedActionAndActionLess covers the inverse
// shape where multiple action-bearing branches all declare the same property
// required AND an action-less branch is present. The action-less branch must
// not skew the equality so the property correctly surfaces at the top level.
func TestFlatten_TopLevelRequired_MixedActionAndActionLess(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {
                "properties": {
                    "action":     {"const": "create"},
                    "project_id": {"type": "string"}
                },
                "required": ["action", "project_id"]
            },
            {
                "properties": {
                    "action":     {"const": "update"},
                    "project_id": {"type": "string"}
                },
                "required": ["action", "project_id"]
            },
            {
                "description": "action-less branch — should not skew branchCount",
                "properties": {
                    "filter": {"type": "string"}
                }
            }
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}
	reqRaw, _ := published["required"].([]any)
	req := make([]string, 0, len(reqRaw))
	for _, r := range reqRaw {
		req = append(req, r.(string))
	}
	sort.Strings(req)
	want := []string{"action", "project_id"}
	if !reflect.DeepEqual(req, want) {
		t.Errorf("Published.required = %v, want %v (project_id is required in every action-bearing branch)", req, want)
	}
}

// TestFlatten_TopLevelTypeArrayForm verifies parseRawSchemaRoot tolerates
// a JSON-Schema-legal array-form top-level "type" (["object","null"]).
// Published output is hard-coded to "object" regardless of input, so the
// raw value is dropped without decoding — a string-only typed field
// would reject the array form and break a perfectly valid schema.
func TestFlatten_TopLevelTypeArrayForm(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": ["object", "null"],
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {"properties": {"action": {"const": "ping"}}, "required": ["action"]}
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten with array-form top-level type: %v", err)
	}
	if got == nil {
		t.Fatal("Flatten returned nil for array-form top-level type")
	}
	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}
	// Published.type must be "object" (scalar) — Anthropic MCP invariant.
	if published["type"] != "object" {
		t.Errorf("Published.type = %v, want \"object\"", published["type"])
	}
}

// TestFlatten_MalformedJSON_ReturnsError asserts Flatten surfaces parse
// errors rather than silently treating the input as schemaless.
func TestFlatten_MalformedJSON_ReturnsError(t *testing.T) {
	_, err := Flatten(SchemaSource([]byte("not json at all")))
	if err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

// TestFlatten_ArrayType_Nullability verifies JSON Schema array-form types
// survive flattening so nullable properties do not degrade to untyped fields.
func TestFlatten_ArrayType_Nullability(t *testing.T) {
	src := SchemaSource([]byte(`{
        "type": "object",
        "properties": {"action": {"type": "string"}},
        "oneOf": [
            {
                "properties": {
                    "action": {"const": "set"},
                    "value": {"type": ["string", "null"], "description": "nullable value"}
                },
                "required": ["action"]
            }
        ]
    }`))
	got, err := Flatten(src)
	if err != nil {
		t.Fatalf("Flatten error: %v", err)
	}
	var published map[string]any
	if err := json.Unmarshal(got.Published, &published); err != nil {
		t.Fatalf("unmarshal Published: %v", err)
	}
	props, ok := published["properties"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties is %T, want map", published["properties"])
	}
	valueProp, ok := props["value"].(map[string]any)
	if !ok {
		t.Fatalf("Published.properties.value is %T, want map", props["value"])
	}
	typeRaw, ok := valueProp["type"].([]any)
	if !ok {
		t.Fatalf("value.type is %T, want []any preserving nullable array form", valueProp["type"])
	}
	gotTypes := make([]string, 0, len(typeRaw))
	for _, v := range typeRaw {
		gotTypes = append(gotTypes, v.(string))
	}
	sort.Strings(gotTypes)
	if want := []string{"null", "string"}; !reflect.DeepEqual(gotTypes, want) {
		t.Errorf("value.type = %v, want %v", gotTypes, want)
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
