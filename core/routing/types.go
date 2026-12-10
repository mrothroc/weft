package routing

import (
	"context"
	"encoding/json"

	coreschema "wefthq.dev/weft/core/schema"
)

// Verb is the neutral CRUD/action vocabulary every Route must dispatch.
//
// VerbAction is the open-ended escape hatch: when a Route needs a non-CRUD
// operation (claim, release, log_progress, complete, batch, …) it surfaces
// the operation under VerbAction and carries the concrete operation name in
// Invocation.Action. This matches the existing tool dispatch shape used by
// internal/plugin and installed plugins — every tool already dispatches on a
// wire-level "action" string.
type Verb string

// Verb constants. The set is closed; adding a seventh verb is a core release.
// The open extension point is Invocation.Action (a string), not the verb
// taxonomy.
const (
	VerbCreate Verb = "create"
	VerbList   Verb = "list"
	VerbGet    Verb = "get"
	VerbUpdate Verb = "update"
	VerbDelete Verb = "delete"
	VerbAction Verb = "action"
)

// AllVerbs returns the canonical, ordered list of every Verb. Useful for
// composition tests and schema generation. The returned slice is a fresh
// allocation each call so callers may safely mutate it.
func AllVerbs() []Verb {
	return []Verb{VerbCreate, VerbList, VerbGet, VerbUpdate, VerbDelete, VerbAction}
}

// Invocation is one routed call after the wire-level {tool, arguments}
// envelope has been decoded. Arguments preserves the raw JSON so the inner
// dispatcher does its own typed parsing — this matches the existing
// internal/plugin and installed-plugin shapes byte-for-byte.
type Invocation struct {
	// Tool is the registered Route name (e.g. "projects", "tasks", "releases").
	Tool string

	// Action is the concrete wire-level action string. Plugins map this to
	// their internal dispatch table. It is always non-empty by the time it
	// reaches the Dispatcher — RouteRegistry.Dispatch rejects empty Action
	// values with INVALID_PARAMS before invoking the Dispatcher.
	Action string

	// Arguments is the raw JSON arguments object as received on the wire.
	// "action" is still present in Arguments so the Dispatcher sees the same
	// shape it sees today via the legacy ToolsHandler / installed-plugin paths.
	Arguments json.RawMessage
}

// ActionDispatcher is the function shape every plugin-owned tool implements.
//
// Returning a *core/plugin.ProtocolError preserves stable Codes (the OODA
// machine-readable signal) end-to-end; any other error returned by a
// Dispatcher is wrapped as a TOOL_ERROR ProtocolError by RouteRegistry.Dispatch
// so the caller always sees a *plugin.ProtocolError on the error path.
type ActionDispatcher func(ctx context.Context, inv Invocation) (json.RawMessage, error)

// SchemaSource is the raw JSON Schema a tool ships in its manifest.
//
// The expected shape is:
//
//	{
//	  "type": "object",
//	  "required": ["action"],
//	  "properties": {
//	    "action": {"type": "string", "enum": ["list", "get", "create", ...]},
//	    ... (optional top-level properties shared across all actions) ...
//	  },
//	  "oneOf": [
//	    {
//	      "properties": {"action": {"const": "list"}, ...per-action fields...},
//	      "required": ["action", ...]
//	    },
//	    ...
//	  ]
//	}
//
// Flatten converts this into a FlattenedSchema with two derived views.
type SchemaSource json.RawMessage

// ParamDef describes a single parameter extracted from a JSON Schema.
//
// ParamDef is a Go type alias for core/schema.ParamDef so Flatten can pass
// per-action parameter slices through without a conversion loop. The legacy
// per-package struct was declared as a byte-identical mirror; the alias
// preserves the local name to minimize call-site churn and makes
// routing.ParamDef and coreschema.ParamDef the SAME type
// (assignment-compatible, not just shape-compatible). Mirrors the earlier
// SchemaProp/Type lift.
type ParamDef = coreschema.ParamDef

// ParamSet is one action's flattened parameter list.
//
// Aliased to core/schema.ParamSet for the same reason as ParamDef above.
// routing.Flatten's PerAction map now matches coreschema.ParseSchema's return
// type exactly, eliminating the per-action conversion loop.
type ParamSet = coreschema.ParamSet

// FlattenedSchema is the dual view produced from a SchemaSource.
//
// Published is the JSON Schema with type:object, top-level properties only,
// and NO top-level oneOf/allOf/anyOf. This is the view safe to publish to an
// Anthropic-style MCP catalog (see test/e2e/mcp/mcp_contract_test.go).
//
// PerAction is the per-action ParamSet table used by CLI flag binding.
//
// Actions is the sorted list of action const values discovered in the source
// oneOf array.
type FlattenedSchema struct {
	Published json.RawMessage
	PerAction map[string]ParamSet
	Actions   []string
}

// Route is one plugin-owned tool.
//
// The minimum viable Route is Route{Name:"x", Dispatcher: fn}. Owner, Verbs,
// Schema, and Description are all optional:
//
//   - Owner empty means the Route is core-owned (no owner-scoped mutation).
//   - Verbs empty means RouteRegistry.Dispatch skips the UNKNOWN_VERB check
//     and passes any action through.
//   - Schema nil means Flatten is skipped at Register time and PerAction
//     metadata is unavailable to the CLI.
//   - Description is informational; surfaced by RegistryView / help text.
type Route struct {
	Name        string
	Description string
	Owner       string
	Verbs       []Verb
	Schema      SchemaSource
	Dispatcher  ActionDispatcher
}

// Registered is what RouteRegistry returns to callers (CLI/MCP). The
// Flattened view is computed once at Register time and is nil iff
// Route.Schema was nil.
type Registered struct {
	Route     Route
	Flattened *FlattenedSchema
}

// NewSimpleRoute is the trivial-case constructor for a Route with no Owner,
// no declared Verbs, and no Schema. Plugin authors who only need to wire a
// dispatcher use this; advanced cases (mode-flip ownership, schema-driven
// CLI help, verb validation) populate Route directly.
func NewSimpleRoute(name string, fn ActionDispatcher) Route {
	return Route{Name: name, Dispatcher: fn}
}
