package routing

import (
	"encoding/json"
	"fmt"
	"sort"
	"wefthq.dev/weft/core/jsonstrict"

	coreschema "wefthq.dev/weft/core/schema"
)

// rawSchemaRoot is the parser shape for an incoming source schema.
//
// The typed fields (Required, Properties, OneOf) carry the keys Flatten
// reasons about directly. Extras carries every other top-level key so
// Flatten can round-trip the unknown set into Published unchanged
// (description, additionalProperties, $schema, $id, …).
//
// Note on top-level "type": JSON Schema allows the root type to be either
// a string ("object") or a string array (["object","null"]). Flatten
// hard-codes the published top-level type to "object" regardless of input
// (this is intentional — the Anthropic MCP catalog only accepts the
// scalar form), so the raw value is never consumed. parseRawSchemaRoot
// deletes "type" from the Extras map without decoding it, which keeps the
// parse tolerant of both shapes (and any future JSON Schema shape) while
// preserving the round-trip-drop behavior at the Published seam.
//
// Populated by parseRawSchemaRoot in a single pass — Flatten no longer
// pays for two full json.Unmarshal scans of the source bytes. See that
// helper for the algorithm and the rationale for not using a custom
// json.UnmarshalJSON method.
type rawSchemaRoot struct {
	Required   []string
	Properties map[string]json.RawMessage
	OneOf      []json.RawMessage

	// Extras captures every other top-level key for round-trip.
	Extras map[string]json.RawMessage
}

// parseRawSchemaRoot decodes the source bytes ONCE into a top-level
// map[string]json.RawMessage (one full byte-scan) and then sub-decodes
// each known typed key from the captured RawMessage slot. Each
// sub-decode walks only the slot bytes — type/required are scalar/array
// values, properties/oneOf are one-level RawMessage captures (no deep
// value decoding). Remaining keys become Extras for round-trip into
// Published.
//
// The legacy implementation called json.Unmarshal on the source bytes
// twice — once into a typed rawSchemaRoot and once into a separate
// `map[string]json.RawMessage` — purely so Flatten could round-trip
// unknown top-level keys into Published. That second full byte-scan is
// the "double Unmarshal" an earlier review flagged.
//
// Why this is a plain helper, not a custom rawSchemaRoot.UnmarshalJSON:
// encoding/json runs a full checkValid scan before dispatching to
// UnmarshalJSON, which would re-introduce a duplicate byte-scan inside
// the seam. Measurements (see BenchmarkFlatten_* in this package):
// custom UnmarshalJSON paths added ~80μs / iter on the production tasks
// schema due to that pre-dispatch validation pass.
//
// Performance footprint vs legacy on the production tasks schema (Apple
// M1 Max, benchtime=5s, count=5, see BenchmarkFlatten_RealTasksSchema):
// time and allocations are statistically indistinguishable (~705μs/iter
// either way, 3158 vs 3163 allocs/iter — the +5 is the cost of the
// helper-function struct return). The architectural cleanup is the
// headline win; the benchmark protects against future regression.
// Allocation reductions beyond stdlib-limits would require moving off
// encoding/json (codegen or a third-party decoder) — out of scope for
// this task.
func parseRawSchemaRoot(src []byte) (rawSchemaRoot, error) {
	var r rawSchemaRoot
	top, err := jsonstrict.Object(src, []string{"type", "required", "properties", "oneOf"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	if err != nil {
		return r, err
	}
	// Drop "type" without decoding: the raw value is never used (Flatten
	// hard-codes the published top-level type to "object"), and JSON Schema
	// allows both string and string-array forms here — decoding into a
	// typed Go string would reject the array form for no benefit.
	delete(top, "type")
	if raw, ok := top["required"]; ok {
		if err := json.Unmarshal(raw, &r.Required); err != nil {
			return r, fmt.Errorf("required: %w", err)
		}
		delete(top, "required")
	}
	if raw, ok := top["properties"]; ok {
		if err := json.Unmarshal(raw, &r.Properties); err != nil {
			return r, fmt.Errorf("properties: %w", err)
		}
		delete(top, "properties")
	}
	if raw, ok := top["oneOf"]; ok {
		if err := json.Unmarshal(raw, &r.OneOf); err != nil {
			return r, fmt.Errorf("oneOf: %w", err)
		}
		delete(top, "oneOf")
	}
	r.Extras = top
	return r, nil
}

// rawSchemaVariant is one entry in the source schema's oneOf array.
type rawSchemaVariant struct {
	Properties map[string]json.RawMessage `json:"properties,omitempty"`
	Required   []string                   `json:"required,omitempty"`
}

// Flatten converts a SchemaSource into a FlattenedSchema with two derived
// views: Published (the Anthropic-MCP-safe flat schema with no top-level
// combinators) and PerAction (the per-action ParamSet table used for CLI flag
// binding).
//
// The expected source shape is documented on SchemaSource. Flatten is
// strict-but-recoverable on most inputs:
//
//   - nil / zero-length src returns (nil, nil) — schemaless Routes are legal.
//   - Source with no oneOf and no properties.action returns a Published view
//     that is the source unchanged (minus passes-through fields) plus an
//     empty PerAction map.
//   - oneOf branches whose action property lacks a const value are skipped
//     (matches core/schema.ParseSchema behavior).
//   - oneOf branches that declare the same top-level property with conflicting
//     types return a clear error naming both branches and the property.
//   - duplicate action consts across oneOf branches return an error from
//     core/schema.ParseSchema (an earlier change fixed the prior silent
//     overwrite). The error names the action and both branch indices so
//     the caller can fix the schema.
//   - properties with an "invalid" type keyword (not a string and not a
//     string array) return an error from core/schema.ParseSchema.
func Flatten(src SchemaSource) (*FlattenedSchema, error) {
	if len(src) == 0 {
		return nil, nil
	}

	// Parse the source structurally so we can reason about the oneOf branches.
	// parseRawSchemaRoot does this in a single pass and also captures every
	// unknown top-level key in root.Extras for round-trip into Published —
	// the legacy implementation paid for a second full json.Unmarshal here.
	root, err := parseRawSchemaRoot([]byte(src))
	if err != nil {
		return nil, fmt.Errorf("routing.Flatten: parsing source schema: %w", err)
	}

	// Delegate per-action extraction to core/schema.ParseSchema. Both
	// views derive from the same source so they stay in lockstep.
	// An earlier change moved the parser from core/cli into the neutral
	// core/schema package to eliminate the routing→cli layering inversion.
	// The CLI surface (internal/cli/pluginproxy) reaches this helper through
	// core/routing.Flatten rather than a core/cli re-export shim, which has
	// since been deleted along with its only consumer (the unused DynamicCLI).
	//
	// routing.ParamSet is a type alias for coreschema.ParamSet, so
	// ParseSchema's return value IS the perAction map (no per-action
	// conversion loop, no sort — ParseSchema already iterates properties
	// in sorted name order for loud-fail determinism, which is exactly the
	// ordering invariant the per-action ParamSet contract promised).
	perAction, err := coreschema.ParseSchema(json.RawMessage(src))
	if err != nil {
		return nil, fmt.Errorf("routing.Flatten: extracting per-action params: %w", err)
	}

	// Build the sorted action list. Prefer the discovered consts over the
	// top-level enum (if both present) — the consts are the source of truth
	// for which branches actually exist.
	actions := make([]string, 0, len(perAction))
	for action := range perAction {
		actions = append(actions, action)
	}
	sort.Strings(actions)

	// Build the Published view. Start with the source top-level properties
	// (excluding oneOf), then hoist per-action properties up to the top
	// level, with type-conflict detection.
	publishedProps := make(map[string]json.RawMessage, len(root.Properties))
	publishedPropType := make(map[string]coreschema.Type, len(root.Properties)) // typed conflict tracking
	publishedPropSource := make(map[string]string, len(root.Properties))

	for name, raw := range root.Properties {
		publishedProps[name] = raw
		var prop coreschema.SchemaProp
		if err := jsonstrict.Project(raw, &prop, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err == nil {
			propType, err := coreschema.UnmarshalType(prop.Type)
			if err == nil {
				publishedPropType[name] = propType
				publishedPropSource[name] = "top-level"
			}
		}
	}

	// requiredAcrossEveryBranch tracks property names that appear in every
	// oneOf branch's required list. After all branches are processed, this
	// set is added to the top-level "required" list. Properties that are
	// required in only SOME branches are NOT top-level required (their
	// requirement is preserved in PerAction).
	branchCount := 0
	requiredCounts := make(map[string]int)

	for branchIdx, rawBranch := range root.OneOf {
		var variant rawSchemaVariant
		if err := jsonstrict.Project(rawBranch, &variant, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			// Skip malformed branches — matches core/schema.ParseSchema.
			continue
		}

		// Identify this branch's action const so error messages can name it,
		// and decide whether the branch contributes to branchCount. ParseSchema
		// skips any branch without an action const, so its per-action map will
		// not contain such branches — and the top-level "required across every
		// branch" calculation must mirror that skip rule. Counting action-less
		// branches inflates branchCount and silently drops properties that ARE
		// required in every contributing branch.
		branchLabel := fmt.Sprintf("oneOf[%d]", branchIdx)
		hasActionConst := false
		if actionRaw, ok := variant.Properties["action"]; ok {
			var actionProp coreschema.SchemaProp
			if err := jsonstrict.Project(actionRaw, &actionProp, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err == nil && actionProp.Const != "" {
				branchLabel = fmt.Sprintf("oneOf[%d](action=%q)", branchIdx, actionProp.Const)
				hasActionConst = true
			}
		}
		if !hasActionConst {
			// Mirror ParseSchema's skip-without-const rule. The branch's
			// properties and required entries do not flow into any
			// per-action ParamSet, so they must not influence the published
			// top-level shape either.
			continue
		}

		branchCount++

		for propName, propRaw := range variant.Properties {
			if propName == "action" {
				continue // action stays at the top level; we'll rebuild its enum below
			}

			var prop coreschema.SchemaProp
			if err := jsonstrict.Project(propRaw, &prop, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
				continue
			}
			newType, err := coreschema.UnmarshalType(prop.Type)
			if err != nil {
				continue
			}

			// Type conflict detection.
			if existingType, seen := publishedPropType[propName]; seen {
				if !existingType.IsEmpty() && !newType.IsEmpty() && !existingType.Equal(newType) {
					// A superset is a compatible upgrade, preserving nullability hints.
					if existingType.IsSubsetOf(newType) {
						publishedProps[propName] = propRaw
						publishedPropType[propName] = newType
						publishedPropSource[propName] = branchLabel
						continue
					}
					if newType.IsSubsetOf(existingType) {
						continue
					}
					existingSource := publishedPropSource[propName]
					return nil, fmt.Errorf(
						"routing.Flatten: property %q declared with conflicting types %q (%s) and %q (%s)",
						propName, existingType.String(), existingSource, newType.String(), branchLabel,
					)
				}
				if existingType.IsEmpty() && !newType.IsEmpty() {
					publishedProps[propName] = propRaw
					publishedPropType[propName] = newType
					publishedPropSource[propName] = branchLabel
				}
				// Same type, both missing, or new missing — keep the existing
				// entry to preserve the first typed/first-seen description. This
				// is deterministic because we iterate root.OneOf in source order,
				// but per-branch iteration over variant.Properties is unordered —
				// that's why we type-check (the canonical assertion) rather than
				// the stringy description.
				continue
			}

			publishedProps[propName] = propRaw
			publishedPropType[propName] = newType
			publishedPropSource[propName] = branchLabel
		}

		// Track required-property counts across branches.
		seenInThisBranch := make(map[string]bool)
		for _, r := range variant.Required {
			if r == "action" || seenInThisBranch[r] {
				continue
			}
			seenInThisBranch[r] = true
			requiredCounts[r]++
		}
	}

	// Rebuild the "action" property at the top level with the discovered
	// const enum, if there was at least one branch.
	if len(actions) > 0 {
		actionProp := map[string]any{
			"type": "string",
			"enum": append([]string(nil), actions...),
		}
		// Preserve description if the source declared one.
		if existing, ok := root.Properties["action"]; ok {
			var existingProp coreschema.SchemaProp
			if err := jsonstrict.Project(existing, &existingProp, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err == nil && existingProp.Description != "" {
				actionProp["description"] = existingProp.Description
			}
		}
		raw, err := json.Marshal(actionProp)
		if err != nil {
			return nil, fmt.Errorf("routing.Flatten: marshaling action property: %w", err)
		}
		publishedProps["action"] = raw
	}

	// Build the top-level required list: every property required across
	// ALL branches, deduped against the source's existing required list.
	topRequiredSet := make(map[string]bool)
	for _, r := range root.Required {
		topRequiredSet[r] = true
	}
	if branchCount > 0 {
		topRequiredSet["action"] = true
	}
	for prop, count := range requiredCounts {
		if count == branchCount && branchCount > 0 {
			topRequiredSet[prop] = true
		}
	}
	topRequired := make([]string, 0, len(topRequiredSet))
	for r := range topRequiredSet {
		topRequired = append(topRequired, r)
	}
	sort.Strings(topRequired)

	// Assemble the published schema. Round-trip unknown top-level keys
	// (description, additionalProperties, $schema, …) unchanged. Extras
	// already excludes the keys rawSchemaRoot.UnmarshalJSON consumed into
	// typed fields (type, properties, required, oneOf), so this is a
	// straight copy — no per-key filtering needed.
	publishedRoot := make(map[string]json.RawMessage, len(root.Extras)+3)
	for k, v := range root.Extras {
		publishedRoot[k] = v
	}

	// type: object
	publishedRoot["type"] = json.RawMessage(`"object"`)

	// properties
	propsRaw, err := json.Marshal(publishedProps)
	if err != nil {
		return nil, fmt.Errorf("routing.Flatten: marshaling published properties: %w", err)
	}
	publishedRoot["properties"] = propsRaw

	// required
	if len(topRequired) > 0 {
		reqRaw, err := json.Marshal(topRequired)
		if err != nil {
			return nil, fmt.Errorf("routing.Flatten: marshaling published required: %w", err)
		}
		publishedRoot["required"] = reqRaw
	}

	publishedJSON, err := json.Marshal(publishedRoot)
	if err != nil {
		return nil, fmt.Errorf("routing.Flatten: marshaling published schema: %w", err)
	}

	return &FlattenedSchema{
		Published: json.RawMessage(publishedJSON),
		PerAction: perAction,
		Actions:   actions,
	}, nil
}
