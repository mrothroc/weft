package schema

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// TestParseSchema_RoundTrip pins the schema-extraction parity: when the
// helper moved from core/cli into core/schema, the behavior had to stay
// byte-identical because the downstream consumer (core/routing/schema.go,
// reached by internal/cli/pluginproxy) depends on the exact per-action
// ParamDef shape it emits.
//
// This test exercises the major branches the production callers rely on:
//   - empty schema returns (nil, nil)
//   - schema with no oneOf returns (nil, nil)
//   - oneOf branches without an action const are skipped
//   - oneOf branches WITH a const populate per-action ParamSets with the
//     required-flag, description, type-default-to-string, and enum values
//     plumbed correctly.
func TestParseSchema_RoundTrip(t *testing.T) {
	t.Run("empty_returns_nil", func(t *testing.T) {
		got, err := ParseSchema(nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("no_oneOf_returns_nil", func(t *testing.T) {
		got, err := ParseSchema(json.RawMessage(`{"type":"object","properties":{"foo":{"type":"string"}}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("oneOf_without_action_const_skipped", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{"properties": {"action": {"type": "string"}}},
				{"properties": {"action": {"const": "create"}, "name": {"type": "string"}}}
			]
		}`)
		got, err := ParseSchema(src)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if _, ok := got["create"]; !ok {
			t.Fatalf("expected action %q in %v", "create", got)
		}
		if len(got) != 1 {
			t.Fatalf("want 1 action, got %d: %v", len(got), got)
		}
	})

	t.Run("required_and_enum_plumbed", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{
					"properties": {
						"action": {"const": "update"},
						"id":     {"type": "string", "description": "record id"},
						"status": {"type": "string", "enum": ["open","closed"]}
					},
					"required": ["action", "id"]
				}
			]
		}`)
		got, err := ParseSchema(src)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		params, ok := got["update"]
		if !ok {
			t.Fatalf("expected action %q in %v", "update", got)
		}
		// Required list excludes "action".
		if want := []string{"id"}; !reflect.DeepEqual(params.Required, want) {
			t.Fatalf("required = %v, want %v", params.Required, want)
		}
		// Properties: collected in map iteration order; sort for stable assertion.
		sort.Slice(params.Properties, func(i, j int) bool {
			return params.Properties[i].Name < params.Properties[j].Name
		})
		want := []ParamDef{
			{Name: "id", Type: "string", Description: "record id", Required: true},
			{Name: "status", Type: "string", Enum: []string{"open", "closed"}},
		}
		if !reflect.DeepEqual(params.Properties, want) {
			t.Fatalf("properties = %#v, want %#v", params.Properties, want)
		}
	})

	t.Run("empty_type_defaults_to_string", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{"properties": {"action": {"const": "ping"}, "msg": {"description": "msg"}}}
			]
		}`)
		got, err := ParseSchema(src)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		params := got["ping"]
		if len(params.Properties) != 1 || params.Properties[0].Type != "string" {
			t.Fatalf("expected single string param, got %v", params.Properties)
		}
	})

	// TestParseSchema_MultiTypeArrayForm is the headline bug-fix for the
	// multi-type array form. The legacy ParseSchema used schemaProp.Type string
	// which silently dropped any property declared with an array-form type
	// like ["string","null"] (json.Unmarshal into a string fails, the branch
	// was caught-and-ignored, and the property never appeared in ParamDef).
	//
	// Post-fix ParseSchema must surface the property with Type set to the
	// first non-"null" element of the array — preserving the single-string
	// shape that the CLI flag-binding switch already understands.
	// Nullable typing (the "null" sibling) is dropped at the
	// ParamDef boundary because the CLI flag layer has no representation
	// for nullability today; routing.Flatten retains full array-form
	// typing in its own pass for the Published schema view.
	t.Run("multi_type_array_form_accepted", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{
					"properties": {
						"action": {"const": "set"},
						"value":  {"type": ["string", "null"], "description": "nullable value"},
						"count":  {"type": ["number", "null"], "description": "nullable count"}
					},
					"required": ["action"]
				}
			]
		}`)
		got, err := ParseSchema(src)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		params, ok := got["set"]
		if !ok {
			t.Fatalf("expected action %q in %v", "set", got)
		}
		byName := map[string]ParamDef{}
		for _, p := range params.Properties {
			byName[p.Name] = p
		}
		if p, ok := byName["value"]; !ok {
			t.Fatalf("property %q dropped from ParamDefs (multi-type Type regression); got %v", "value", params.Properties)
		} else if p.Type != "string" {
			t.Errorf("value.Type = %q, want %q (first non-null type)", p.Type, "string")
		}
		if p, ok := byName["count"]; !ok {
			t.Fatalf("property %q dropped from ParamDefs (multi-type Type regression); got %v", "count", params.Properties)
		} else if p.Type != "number" {
			t.Errorf("count.Type = %q, want %q (first non-null type)", p.Type, "number")
		}
	})

	// TestParseSchema_NullOnlyType_DefaultsToString documents the edge case
	// where a property declares Type:["null"] with no non-null sibling.
	// The CLI flag layer has no "null" type so we fall back to the same
	// default used for empty Type ("string"), keeping the param visible.
	t.Run("null_only_type_defaults_to_string", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{
					"properties": {
						"action": {"const": "clear"},
						"slot":   {"type": ["null"]}
					},
					"required": ["action"]
				}
			]
		}`)
		got, err := ParseSchema(src)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		params := got["clear"]
		if len(params.Properties) != 1 {
			t.Fatalf("expected 1 property, got %d: %v", len(params.Properties), params.Properties)
		}
		if got, want := params.Properties[0].Type, "string"; got != want {
			t.Errorf("slot.Type = %q, want %q (fallback for null-only type)", got, want)
		}
	})

	// TestParseSchema_InvalidType_ReturnsError verifies non-string / non-
	// string-array type values are rejected loudly rather than silently
	// dropped. (Parity with routing.unmarshalSchemaType.)
	t.Run("invalid_type_returns_error", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{
					"properties": {
						"action": {"const": "bad"},
						"x":      {"type": 123}
					},
					"required": ["action"]
				}
			]
		}`)
		_, err := ParseSchema(src)
		if err == nil {
			t.Fatal("expected error for non-string/array type, got nil")
		}
		if !strings.Contains(err.Error(), "type") {
			t.Errorf("error %q must mention the offending field", err.Error())
		}
	})

	// TestParseSchema_DuplicateActionConst_ReturnsError is a behavioral fix
	// for the duplicate-action-const case. Two oneOf branches that
	// share the same action const used to overwrite each other silently —
	// the second write won and the first branch's params disappeared.
	// Post-fix ParseSchema returns an error naming the action and both
	// branch indices so callers cannot accidentally ship a schema that
	// publishes a flag set that does not match every branch.
	t.Run("duplicate_action_const_returns_error", func(t *testing.T) {
		src := json.RawMessage(`{
			"oneOf": [
				{
					"properties": {
						"action": {"const": "update"},
						"id":     {"type": "string"}
					},
					"required": ["action", "id"]
				},
				{
					"properties": {
						"action": {"const": "update"},
						"name":   {"type": "string"}
					},
					"required": ["action", "name"]
				}
			]
		}`)
		_, err := ParseSchema(src)
		if err == nil {
			t.Fatal("expected error for duplicate action const, got nil")
		}
		msg := err.Error()
		if !strings.Contains(msg, "update") {
			t.Errorf("error %q must name the duplicated action const", msg)
		}
		if !strings.Contains(msg, "duplicate") && !strings.Contains(msg, "conflict") {
			t.Errorf("error %q must signal the conflict", msg)
		}
	})
}
