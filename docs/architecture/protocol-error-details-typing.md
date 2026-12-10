# Decision: `ProtocolError.Details` stays `map[string]any`

**Status:** Decided — KEEP `map[string]any` (defer any change to a future
single-source-of-truth wire-types unification).

**Scope:** `core/plugin/transport/envelope.go` `ProtocolError.Details`.

**Source:** v10.0 P1 second-round code review of
`core/plugin/transport/envelope.go:78` (MAINTAINABILITY LOW).

## Question

Should `ProtocolError.Details` be typed `map[string]any` (current) or changed
to `map[string]json.RawMessage` to defer per-value deserialization?

```go
// core/plugin/transport/envelope.go
type ProtocolError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}
```

## Decision

Keep `map[string]any`.

## Rationale (three axes)

1. **Wire compatibility — neutral, no gain.** Both `map[string]any` and
   `map[string]json.RawMessage` encode the identical JSON object on the wire.
   `core/plugin/protocol_aliases.go` is no longer a parallel clone: since the v10
   P1 alias collapse it is a set of type aliases
   (`ProtocolError = coretransport.ProtocolError`), so `envelope.go` is the
   single definition. The task's original "change both or neither" warning
   predates that collapse — a change to `envelope.go` alone now updates both
   names. No receiver gains anything from switching the value type.

2. **Consumer ergonomics — strongly favors KEEP.** Every current writer and
   reader works with typed Go values, not raw bytes:
   - `internal/cli/pluginproxy/ooda.go` — `renderOODAError(..., details map[string]any)` assigns `env.Details = details`.
   - `internal/cli/pluginproxy/dispatch.go` — constructs `map[string]any{...}` literals and passes through `resp.Error.Details` / `protocolErr.Details`.
   - `plugins/weft-local/handlers_interchange_import.go` — `addProtocolDetails` / `importFailureError` build `map[string]any{"imported": ..., "rolled_back": true}` and range over `pe.Details` into `map[string]any`.
   - Tests assert typed access (e.g. `got.Details["next_action"].(string)`).

   Switching to `map[string]json.RawMessage` would force a two-stage
   `json.Marshal` at every construction site and a `json.Unmarshal` at every
   read site, for no current consumer benefit.

3. **"No interface{} smuggling" stance — KEEP is consistent.** That stance was
   scoped to the package's *opaque plugin-specific payloads* —
   `Request.Params` and `Response.Result` — which are intentionally
   `json.RawMessage` because the transport must not interpret them. By
   contrast `ProtocolError.Details` is the *spec-defined, protocol-owned
   free-form error-context map* (`specs/plugin/schemas/protocol_error.json`:
   `"details": { "type": "object", "additionalProperties": true }`). It is not
   an opaque plugin payload, so it does not fall under the no-smuggling rule.

## When to revisit

If a single source-of-truth wire-types layer is ever extracted from the JSON
schemas (design risk R1, the architectural endgame), reconsider
`ProtocolError.Details` there — generated from
`specs/plugin/schemas/protocol_error.json` — with migration helpers and tests,
rather than as an isolated hand edit. Until then, keeping the divergence
minimal (one free-form map typed for ergonomic typed access) is the correct
call. Follow-up tracked on the v10 backlog.

## Rendering on the MCP path

`internal/mcp/plugin_tool.go` renders the plugin's typed code **and** `Details`,
matching the CLI path in `internal/cli/pluginproxy`. The old `MapError` was deleted
rather than wired: it switched on `core/apperrors` sentinels that cannot occur on
the wire path, so wiring it in was never available. Tested dead code that encodes
the right answer reads as coverage; delete or wire it, never leave it.
