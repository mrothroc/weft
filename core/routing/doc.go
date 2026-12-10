// Package routing defines the plugin-owned command/tool routing contract.
//
// It is the neutral surface through which a CLI or MCP domain command reaches
// a plugin-owned tool dispatcher, replacing today's compiled-into-the-host
// wiring. An earlier refactor introduced the contract; subsequent migrations
// moved existing call sites onto it.
//
// # Contract summary
//
//   - A Route is a neutral handle to one plugin-owned tool: Name, Description,
//     Owner, the set of Verbs the tool accepts, an optional JSON Schema, and
//     an ActionDispatcher.
//   - The six Verb constants — VerbCreate, VerbList, VerbGet, VerbUpdate,
//     VerbDelete, VerbAction — are the neutral CRUD/action vocabulary every
//     Route must dispatch. VerbAction is the open-ended escape hatch for
//     non-CRUD operations whose concrete name is carried on the wire as
//     Invocation.Action.
//   - A RouteRegistry holds the live set of Routes with owner-aware mutation
//     (Register / ReplaceOwned / UnregisterOwner) and dispatch-snapshot-under-
//     RLock semantics that match the in-flight ownership-swap rule from
//     internal/plugin.ToolsHandler.HandlerFunc.
//   - RouteRegistry.Dispatch is the single function every host (CLI, MCP,
//     installed plugins) calls. It decodes the wire-level {tool, arguments} envelope,
//     looks up the Route, validates the verb, and forwards to the Dispatcher.
//   - Every error returned across the routing boundary is a
//     *core/plugin.ProtocolError with a stable Code (the OODA machine-readable
//     signal) plus a human-readable Message. Inner dispatcher ProtocolErrors
//     pass through unchanged so plugin-specific codes (RATE_LIMIT,
//     AUTH_REQUIRED, …) survive the registry boundary.
//
// # Schema flattening
//
// Flatten converts a tool's source JSON Schema — which uses the
// {properties.action, oneOf:[{properties:{action:{const:"<verb>"}, …}, …]}
// pattern — into two derived views from one source of truth:
//
//   - FlattenedSchema.Published: a JSON Schema with type:object, top-level
//     properties only, and NO top-level oneOf/allOf/anyOf. Every per-action
//     property is hoisted to the top level. This is the Anthropic-MCP
//     publishable view enforced by test/e2e/mcp/mcp_contract_test.go.
//   - FlattenedSchema.PerAction: keyed by action const, the ParamSet (typed
//     properties + required list) used by the CLI to build per-action flag
//     parsers. Delegates to core/schema.ParseSchema for the per-action
//     extraction so both views stay in lockstep. (A prior refactor moved this
//     helper out of core/cli into the neutral core/schema package to eliminate
//     the routing→cli layering inversion.)
//
// # Neutrality invariants
//
//   - This package imports only core/plugin (for ProtocolError + the wire
//     envelope) and core/schema (for the ParseSchema helper) plus stdlib.
//   - It imports NO domain packages: not internal/model, not internal/service,
//     not internal/storage, not plugins/, not provider contracts. The
//     lint-core-purity tool (tools/lint-core-purity/main.go) scans core/ and
//     enforces this at every CI run.
//   - No domain vocabulary appears in any exported identifier here. The domain
//     entity terms (task, release, project, journey, design, epic) are absent — weft:allow-core-vocab (this line names them only to record their absence).
//     They belong to the plugins on top of this contract.
//
// # Related artifacts (this contract subsumes)
//
//   - internal/plugin/tools_handler.go — current in-process ToolsHandler.
//   - core/schema/schema.go — neutral per-action ParseSchema helper
//     (extracted from core/cli in a prior refactor).
//   - internal/cli/pluginproxy — the live schema→Cobra→dispatch path
//     (command_builder.go, flag_codec.go, dispatch.go).
//   - cloud plugin tool handler — cross-repo cloud-side mirror.
//
// # Initial scope
//
// This package ships as the neutral contract definition plus tests that prove
// all six verbs round-trip and that the OODA error shape + schema-flattening
// invariants are preserved. It does NOT rewire any existing handler onto the
// contract — that is handled by subsequent call-site migrations.
package routing
