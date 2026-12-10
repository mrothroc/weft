// Package schema provides neutral JSON-Schema parsing primitives used by
// any layer that needs to derive per-action parameter sets from a tool's
// declared schema.
//
// This package was extracted from core/cli so that core/routing — a base
// package — does not have to import the CLI-named package just to call
// ParseSchema. The old dependency direction (core/routing → core/cli) was
// a layering inversion: routing is upstream of any CLI surface and should
// not name a presentation-layer dependency in its import graph.
//
// All identifiers (ParseSchema, ParamSet, ParamDef) are preserved
// verbatim and the behavior is byte-identical to the prior
// core/cli implementation. The dead core/cli re-export shim was removed
// once its only consumer (the unused DynamicCLI) was deleted; the live
// schema→Cobra→dispatch path is internal/cli/pluginproxy, which calls
// core/routing.Flatten (and through it this package) directly.
//
// A later change added the following ParseSchema improvements:
//   - ParseSchema now accepts array-form Type declarations like
//     ["string","null"]. A CLI flag layer can only switch on a single
//     primary type, so ParamDef.Type is set to the first non-"null" type
//     from the parsed set. Properties that previously vanished silently
//     when declared nullable now surface with the correct primary type.
//   - ParseSchema now returns an error when two oneOf branches share
//     the same action const (it used to silently overwrite). This forces
//     authors to fix the schema rather than ship a flag set that does
//     not match every branch.
//   - The schemaType / UnmarshalType helpers used by core/routing.Flatten
//     are exported from this package so both parsers share one source
//     of truth for type-string handling.
//
// ActionParams was renamed to ParamSet so the routing package can
// re-export the canonical struct via Go type alias (routing.ParamSet =
// ParamSet) without dragging the "Action" vocabulary into the schema
// namespace. The transitional ActionParams back-compat alias was removed
// once all consumers migrated to ParamSet.
package schema

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
)

// ParamSet holds the parameters for a specific action — the flattened
// per-action parameter list extracted from a JSON Schema's oneOf branch.
//
// Renamed from ActionParams so the routing package can re-export the
// canonical type via alias without pulling routing's "Action" vocabulary
// into the schema-package namespace.
type ParamSet struct {
	Properties []ParamDef
	Required   []string
}

// ParamDef describes a single parameter extracted from JSON Schema.
type ParamDef struct {
	Name        string
	Type        string // "string", "number", "boolean", "array", "object"
	Description string
	Required    bool
	Enum        []string // for constrained values
}

// Type is the parsed-and-normalized form of a JSON Schema "type" keyword.
//
// JSON Schema allows the type to be either a string ("string") or an
// array of strings (["string","null"]). Type preserves the multi-valued
// shape and sorts entries with "null" demoted to the end so callers can
// always reach the primary type at index 0 (when present).
//
// Lifted from core/routing to give both ParseSchema and
// core/routing.Flatten a single shared parser.
type Type []string

// UnmarshalType decodes a raw JSON Schema "type" value as either a single
// string ("string") or a string array (["string","null"]). Returns
// (nil, nil) for missing/null input and an error for malformed input
// (e.g. a number, an object, or a heterogeneous array).
//
// The returned Type is normalized: empty entries are dropped, duplicates
// are deduped, and "null" sorts to the end so primary-type extraction is
// `t[0]` when the type list is non-empty and not solely "null".
func UnmarshalType(raw json.RawMessage) (Type, error) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, nil
	}

	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return normalizeType(single), nil
	}

	var multiple []string
	if err := json.Unmarshal(raw, &multiple); err == nil {
		return normalizeType(multiple...), nil
	}

	return nil, fmt.Errorf("schema type must be a string, array of strings, or null")
}

func normalizeType(values ...string) Type {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		set[value] = true
	}
	out := make(Type, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i] == "null" {
			return false
		}
		if out[j] == "null" {
			return true
		}
		return out[i] < out[j]
	})
	return out
}

// IsEmpty reports whether the parsed type is missing entirely.
func (t Type) IsEmpty() bool {
	return len(t) == 0
}

// Equal reports whether two parsed Types contain the same entries in the
// same order (Type is normalized so order equality implies set equality).
func (t Type) Equal(other Type) bool {
	if len(t) != len(other) {
		return false
	}
	for i := range t {
		if t[i] != other[i] {
			return false
		}
	}
	return true
}

// IsSubsetOf reports whether every entry in t also appears in other.
func (t Type) IsSubsetOf(other Type) bool {
	if len(t) > len(other) {
		return false
	}
	otherSet := make(map[string]bool, len(other))
	for _, value := range other {
		otherSet[value] = true
	}
	for _, value := range t {
		if !otherSet[value] {
			return false
		}
	}
	return true
}

// String renders the parsed type as a pipe-separated list ("string|null").
func (t Type) String() string {
	return strings.Join(t, "|")
}

// Primary returns the first non-"null" type from the parsed set, or the
// empty string if the type is missing or contains only "null". Used by
// per-action ParamDef extraction where the consumer (the CLI flag layer)
// switches on a single Go-style type string.
func (t Type) Primary() string {
	for _, v := range t {
		if v != "null" {
			return v
		}
	}
	return ""
}

// schemaRoot is the top-level structure of a JSON Schema used by tool declarations.
type schemaRoot struct {
	Properties map[string]json.RawMessage `json:"properties"`
	OneOf      []json.RawMessage          `json:"oneOf"`
}

// schemaVariant is one entry in the oneOf array, representing an action variant.
type schemaVariant struct {
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

// SchemaProp represents a single property definition in JSON Schema.
//
// Type is stored as json.RawMessage so the helper accepts both the
// single-string form ("string") and the array form (["string","null"]).
// Use UnmarshalType to decode it.
//
// Exported so core/routing can share the same property-decoding shape.
type SchemaProp struct {
	Type        json.RawMessage `json:"type,omitempty"`
	Const       string          `json:"const,omitempty"`
	Description string          `json:"description,omitempty"`
	Enum        []string        `json:"enum,omitempty"`
}

// ParseSchema parses a JSON Schema and returns per-action parameter maps.
// It looks for the "oneOf" array where each entry has an "action" property
// with a "const" value identifying the action, and other properties defining
// the action's parameters.
//
// Returns an error when:
//   - the schema is not valid JSON
//   - a property declares a "type" that is neither a string nor an array
//     of strings (e.g. a number or an object)
//   - two oneOf branches share the same "action" const value (this used
//     to silently overwrite; an earlier change made it a hard error)
//
// Properties with array-form Type (e.g. ["string","null"]) surface in
// ParamDef.Type as the first non-"null" entry. Null-only types fall back
// to "string" so the param remains addressable from the CLI flag layer.
func ParseSchema(schema json.RawMessage) (map[string]ParamSet, error) {
	if len(schema) == 0 {
		return nil, nil
	}

	if err := validateProjectionKeys(schema); err != nil {
		return nil, err
	}
	var root schemaRoot
	if err := jsonstrict.Project(schema, &root, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, fmt.Errorf("parsing schema: %w", err)
	}

	if len(root.OneOf) == 0 {
		return nil, nil
	}

	result := make(map[string]ParamSet)
	firstBranchOf := make(map[string]int) // action const -> first branch idx that defined it

	for branchIdx, raw := range root.OneOf {
		var variant schemaVariant
		if err := jsonstrict.Project(raw, &variant, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			continue
		}

		// Find the action name from the "action" property's "const" value.
		actionRaw, ok := variant.Properties["action"]
		if !ok {
			continue
		}
		var actionProp SchemaProp
		if err := jsonstrict.Project(actionRaw, &actionProp, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			continue
		}
		if actionProp.Const == "" {
			continue
		}
		actionName := actionProp.Const

		// Loud-fail on duplicate action const. The legacy behavior silently
		// overwrote the first branch with the second, which meant the
		// per-action ParamSet shipped to the CLI did not match every branch
		// — exactly the kind of schema bug a parser should refuse rather
		// than mask.
		if prior, dup := firstBranchOf[actionName]; dup {
			return nil, fmt.Errorf(
				"duplicate action const %q in schema: oneOf[%d] and oneOf[%d] both declare it",
				actionName, prior, branchIdx,
			)
		}
		firstBranchOf[actionName] = branchIdx

		// Build the required set (excluding "action" itself).
		requiredSet := make(map[string]bool)
		var requiredList []string
		for _, r := range variant.Required {
			if r != "action" {
				requiredSet[r] = true
				requiredList = append(requiredList, r)
			}
		}

		// Extract properties (excluding "action").
		var params []ParamDef
		// Iterate in sorted name order so loud-fail errors (e.g. invalid
		// Type) are deterministic when multiple properties are malformed.
		propNames := make([]string, 0, len(variant.Properties))
		for name := range variant.Properties {
			propNames = append(propNames, name)
		}
		sort.Strings(propNames)

		for _, propName := range propNames {
			if propName == "action" {
				continue
			}
			propRaw := variant.Properties[propName]
			var prop SchemaProp
			if err := jsonstrict.Project(propRaw, &prop, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
				continue
			}
			parsedType, err := UnmarshalType(prop.Type)
			if err != nil {
				return nil, fmt.Errorf(
					"oneOf[%d](action=%q): property %q: invalid type: %w",
					branchIdx, actionName, propName, err,
				)
			}
			paramType := parsedType.Primary()
			if paramType == "" {
				// Empty Type or null-only Type both fall back to "string"
				// — the CLI flag layer has no "null" representation and
				// the legacy behavior defaulted to "string" for empty.
				paramType = "string"
			}
			params = append(params, ParamDef{
				Name:        propName,
				Type:        paramType,
				Description: prop.Description,
				Required:    requiredSet[propName],
				Enum:        prop.Enum,
			})
		}

		result[actionName] = ParamSet{
			Properties: params,
			Required:   requiredList,
		}
	}

	return result, nil
}

// Validate consumed schema keywords before recovery can skip an invalid branch.
// JSON Schema remains open: only the exact keys that these readers consume
// have a spelling contract; property names and extension keywords remain data.
func validateProjectionKeys(raw []byte) error {
	root, err := jsonstrict.Object(raw, []string{"oneOf", "properties", "required", "type"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	if err != nil {
		return err
	}
	checkProperties := func(raw json.RawMessage) error {
		var properties map[string]json.RawMessage
		if json.Unmarshal(raw, &properties) != nil {
			return nil
		}
		for _, value := range properties {
			var object map[string]json.RawMessage
			if json.Unmarshal(value, &object) != nil || object == nil {
				continue
			}
			if _, err := jsonstrict.Object(value, []string{"type", "const", "description", "enum"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := checkProperties(root["properties"]); err != nil {
		return err
	}
	var branches []json.RawMessage
	if json.Unmarshal(root["oneOf"], &branches) != nil {
		return nil
	}
	for _, branch := range branches {
		var object map[string]json.RawMessage
		if json.Unmarshal(branch, &object) != nil || object == nil {
			continue
		}
		fields, err := jsonstrict.Object(branch, []string{"properties", "required"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
		if err != nil {
			return err
		}
		if err := checkProperties(fields["properties"]); err != nil {
			return err
		}
	}
	return nil
}
