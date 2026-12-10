# internal/testutil/fixture — Reusable Generic Plugin Test Harness

## Objective
Provide a single, canonical, **non-SDLC** plugin/test harness that v8.7 (and
later) tests can import to exercise daemon, executor, plugin-routing, and
context-hydration paths without dragging the SDLC vocabulary (task / release /
design / decision / project / epic / journey) into core or pluginproxy
isolation tests.

## Current State
- `internal/cli/pluginproxy/compat_test.go` and
  `internal/cli/pluginproxy/integration_test.go` (v8.6 PR-9 / PR-11) define
  ad-hoc widget-tracker fixtures inline. These are good shape but private to
  the pluginproxy package and not reusable by `internal/daemon`,
  `internal/executor`, `internal/plugin`, or `core/worker/...` tests.
- No shared `internal/testutil/fixture` package exists yet.

## Success Criteria
- Single Go package `package fixture` at `internal/testutil/fixture/`.
- Exposes (a) a non-SDLC entity domain ("widget-tracker"), (b) a generic
  queue provider yielding work items, (c) a generic context provider
  yielding context packets, (d) a command/resource surface routable via
  pluginproxy / MCP, (e) a workflow / process definition exercising
  queue + context + command path.
- AC greps clean:
  - `rg -n 'package fixture' internal pkg core plugins` → exactly the
    canonical package, no duplicates.
  - `rg -n 'TODO.*fixture plugin|fake SDLC|temporary harness|not yet implemented' internal core test plugins` → zero new hits.
- `go test ./internal/testutil/fixture/... ./internal/plugin ./internal/daemon ./internal/executor ./core/worker/...` passes.
- At least two v8.7 tests reuse the harness (this PR will refactor the
  pluginproxy widget-tracker fixtures to import from `internal/testutil/fixture`
  to satisfy the AC immediately).

## Technical Design
The harness models a fictional "widget-tracker" domain: widgets have an id,
name, color, and a status (`pending` / `tracking` / `archived`). The
package exports:

- `Domain` constants: `EntityKindWidget`, `WidgetStatusPending`, etc.
- `Widget` struct (plain Go value type, no SDLC fields).
- `Manifest()` returning a `*plugin.Manifest` declaring a `widgets`
  bundle tool with `create` / `list` / `get` / `track` / `archive` actions.
- `Schema()` returning the canonical JSON schema for the widget tool.
- `NewQueueProvider(seed ...Widget)` returning an in-memory implementation
  that adapts to the generic queue contract (modelled on `executor.TaskSource`
  lease/ack semantics) so it can stand in for SDLC queue providers in
  daemon tests. Returns generic `WorkItem` values keyed by widget id.
- `NewContextProvider(packets ...ContextPacket)` returning an in-memory
  context provider that hands back generic context packets (kind/subject/
  evidence/metadata) — the same shape the v8.7 generic-knowledge-hydration
  task will land in core.
- `NewTransport(opts ...TransportOption)` returning a `plugin.Transport`
  that records routed requests and produces canned responses (the v8.6
  fakeTransport pattern, hoisted out of the pluginproxy package).
- `NewDiscoveredPlugin()` returning a `plugin.DiscoveredPlugin` bundling
  manifest + transport for `PluginManager.LoadDiscoveredWithTransport`.
- `NewWorkflow()` returning a `*process.ProcessDefinition` modeling
  `pending → tracking → archived` with one gate per transition.

Hard constraint: NO imports of `internal/model/{task,release,design,project,
epic,journey,decision}` and NO occurrences of SDLC vocabulary in identifiers,
field names, schema property names, or comments under
`internal/testutil/fixture/`. A `package_invariants_test.go` enforces this
via a file walker similar to
`assertPluginproxyProductionHasNoSDLCCommands` in PR-11.

## Implementation Steps
1. Scaffold `doc.go` + `widget.go` (domain values) + invariants test.
2. Add `manifest.go` (manifest + schema + DiscoveredPlugin builder).
3. Add `transport.go` (recording transport, hoisted from
   pluginproxy/test_helpers_test.go pattern).
4. Add `queue.go` (generic in-memory queue + lease/ack).
5. Add `context.go` (generic context packets + provider).
6. Add `workflow.go` (process definition).
7. Refactor the two v8.7-touched pluginproxy integration tests
   (compat_test.go widget plugin + integration_test.go widget plugin)
   to import the harness, satisfying the "two v8.7 tests reuse" AC.
8. Run `go test ./internal/testutil/fixture/... ./internal/plugin ./internal/daemon ./internal/executor ./core/worker/...`.
9. Run AC greps; address any new hits.

## Monitoring & Alerting
N/A — pure testing utility. The invariants test fails fast if anyone adds
SDLC vocabulary to the package.

## Security Considerations
N/A — test-only code, no production wiring, no secrets, no IO outside the
process (the transport is fully in-memory).
