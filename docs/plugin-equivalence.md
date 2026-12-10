# Plugin Equivalence

Each weft plugin owns a complete, independent vertical slice of its domain: lifecycle YAMLs (consumed from `sdlc-contract`), gate functions, generated Go status constants, OpenAPI enum fragments, tools, services, and storage. There is no shared library between plugins by design.

After v7 (P1-P6) this is the shipped architecture, not aspiration. The bundled `weft-local` plugin (this repo) and any installed SDLC plugin (a separate binary) are independently buildable, independently testable standalone slices that share only `core/` and the `sdlc-contract` data module.

## Capability ownership boundaries

Read this first. Cross-session confusion (wrong claims like "core is storage-agnostic", an invented `weft c2 start` command, "local is single-worker") has repeatedly cost time. This matrix and the corrections below are the authoritative answer to "who owns what".

Three participants: **`core/`** (the host — routes to the active plugin and owns a few bounded-context stores outright), the bundled **`weft-local`** plugin (the reference SDLC slice, ships inside the host binary), and **another installed provider** (a separate binary that supersedes `weft-local` for the components it owns, by source precedence).

| Capability | `core/` (host) | `weft-local` (bundled) | another installed provider |
|---|---|---|---|
| SDLC storage (tasks, epics, releases, designs) | routes to the active `storage` owner; owns **no** SDLC store | authoritative: SQLite `.weft/sdlc.db` | its own store, whatever backend it chooses |
| Quest / focus-session store | **owns `.weft/quest.db`** — a core capability, not a plugin one | consumes via core; may register sinks | consumes via core; may register sinks |
| Daemon / escalation store | **owns `.weft/daemon.db`** | — | — |
| Worker engine | `core/worker` **is** the engine; `TaskLeaser` + `WorkerLifecycle` are the pluggable seams | supplies the SQLite lease **pool** | may supply its own leaser and lifecycle backend |
| Fleet / command-and-control client | **none** | **none** | inside the provider, if it has one |
| `c2` evidence types | host `pkg/c2/evidence` (types only — no client) | — | may consume |
| Gates, tools, lifecycle YAML, review | routes to the active owner; owns none | reference implementation | own equivalents |

### Corrections for common cross-session mistakes

- **Core is not "storage-agnostic" in the sense of owning nothing.** It routes *SDLC* storage to a plugin, but it directly owns two bounded-context stores of its own — `.weft/quest.db` and `.weft/daemon.db` — one SQLite file per bounded context (enforced by `tools/lint-table-ownership`). Quest is a **core** capability with plugin *sinks*, not a plugin-owned store.
- **There is no `weft c2 start`** — nor any `weft c2` command. The host has no fleet / command-and-control client; any such client lives inside the provider that needs it, and you never drive it from the host CLI. Workers start with `weft worker …` and are scheduled with `weft scheduler …`.
- **`weft-local` is not single-worker.** Local mode runs a SQLite-backed worker *pool* on the same `core/worker` engine any other worker backend uses. The only difference is the injected `TaskLeaser` / `WorkerLifecycle` implementation — the engine is shared (`core/worker/backend.go`).
- **weft-local's `.weft/sdlc.db` and core's `.weft/quest.db` / `.weft/daemon.db` are the only SQLite stores weft itself ships.** Another storage provider's backend is its own business; nothing in core assumes it is SQLite.
- **Worker taxonomy is `local` / `remote` / `cloud`**, derived from taxonomy *labels* (`roster.LocationLocal` / `LocationRemote` / `LocationCloud`), not from which plugin is active. `remote` is a self-managed worker on a different machine; the `cloud` label (`class=cloud`) marks a provider-managed worker.
- **Two per-worker files, two lifecycles.** `~/.weft/workers/<id>.json` holds worker **credentials** (issued once by `weft worker register`; see `internal/worker/credential_source_file.go`). `<runtime-root>/workers/<id>.json` (default runtime root `~/.weft/runtime`, relocated by `WEFT_RUNTIME_DIR`; credentials are never relocated) holds the **runtime registry** entry — identity/liveness of a currently-running worker (`internal/worker/runtimeregistry/`). Different files, different lifecycles; don't conflate them.

See also [architecture/worker-credential-auth-boundary.md](architecture/worker-credential-auth-boundary.md) (the credential vs. runtime identity boundary) and [architecture/daemon-stdio-protocol.md](architecture/daemon-stdio-protocol.md) (how the daemon drives worker/scheduler/gate work over stdio).

## The principle

A plugin is replaceable. When an installed storage/review plugin's mode predicate matches the active config, it takes over storage, gates, tools, and lifecycle wiring from `weft-local`. Core does not multiplex — `internal/plugin.PluginManager.Reconcile` (v7 P4) computes one winner per component using the source rank `project-local > user-installed > embedded > bundled`, with a deterministic tie-break within equal rank (`auth` prefers a credential-consuming plugin; `review` prefers more declared gate types; remaining ties compare names) and a WARN log on the loser. The only way that swap stays clean is if each plugin carries everything it needs to define its slice of the system.

The default local plugin (`weft-local`) is **bundled** — shipped inside the host binary — but bundling is a *distribution* choice, **not** an in-process privilege. As of v10 (P1–P4 of `train:v10-new`) the host materializes the bundled plugin to a cache and drives it as an ordinary **subprocess over the `core/plugin/transport` stdio protocol**, through the same discovery/load path a user-installed plugin uses; P3 took the local plugin off the in-process embedded transport. "Equivalence" is therefore literal at runtime: the bundled local plugin and an external installed plugin reach core over the *same* wire. Note there are three precedence mechanisms (discovery name-dedup orders `project > user/installed > bundled > embedded`; the component-ownership rank above orders embedded ahead of bundled for cross-name ties only; the capability registry reuses that rank to pick one contributor for a same-name capability) — see [architecture/bundled-plugins.md](architecture/bundled-plugins.md#precedence-three-mechanisms).

## What each plugin owns

The bundled `weft-local` plugin provides the reference implementation for each
artifact below. Any installed plugin supplies its own equivalents (its own gate
functions, generated Go status constants, OpenAPI enum fragments, storage
backend, tool handlers + schemas, services, and manifest):

| Artifact | weft-local |
|----------|------------|
| Lifecycle YAML source | `wefthq.dev/weft/sdlc-contract` (imported via `sdlccontract.MustRead`) |
| Gate functions | [`plugins/weft-local/internal/gates/`](../plugins/weft-local/internal/gates/) |
| Generated Go consts | [`plugins/weft-local/internal/model/*_lifecycle_generated.go`](../plugins/weft-local/internal/model/) |
| OpenAPI enum fragments | [`api/task_status_enum.yaml`](../api/task_status_enum.yaml) |
| Storage | SQLite (in this repo, under `plugins/weft-local/internal/storage/`) |
| Tools (MCP + CLI dispatch) | `plugins/weft-local/internal/toolhandler/` (handler + schema in `plugins/weft-local/schemas/*.json`). Both the MCP catalog and the cobra CLI surface come from the same schema — MCP via `internal/mcp/plugin_tool.go`, CLI via `internal/cli/pluginproxy/`. See [`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md). |
| Services (business logic) | `plugins/weft-local/internal/service/` |
| Plugin manifest | embedded in this binary |

Both plugins consume the same domain-free `core/process`, `core/transition`, and `core/gate` packages. Anything shared lives in `core/` or the `sdlc-contract` module; anything domain-specific lives in the plugin.

## Why this exists

Three failure modes drove the decision:

1. **Cross-repo coupling.** A shared status library would force every status edit to land in one repo before either plugin could ship. Status changes need to land alongside the code that consumes them — keeping the contract tight (just YAML) lets either plugin add a state without forcing the other to coordinate.
2. **Drift between published artifacts.** Each plugin ships its own OpenAPI; clients pinned to one plugin's contract should not be perturbed by the other plugin's edits.
3. **Silent fallback during mode flips.** A core that multiplexes (route to two providers and pick at runtime) can silently fall through to the wrong implementation when one path errors. v7 P4 made the ownership map authoritative — `OwnerForComponent(component) (string, bool)` returns at most one plugin, and the MCP tool catalog is hot-reloaded with `notifications/tools/list_changed` after every successful mode flip.

The lifecycle YAML sits at the top of the chain (see [architecture.md](architecture.md#lifecycle-yaml-source-of-truth-arc)). Both plugins import the same canonical YAMLs from `sdlc-contract`. Each runs its own codegen and ships its own internal types.

## What this costs

The architecture is honest: equivalence has duplication.

- **Gate logic duplicated when both plugins implement the same conceptual check.** `release_shipped` exists in weft-local with operator-local heuristics; another installed plugin can implement it with its own heuristics. They are *different* checks against the same transition shape — but the wiring around them (binding name, `core/gate.GateFunc` adapter, registry registration) is duplicated.
- **Tool dispatcher duplicated.** An installed plugin has its own tool dispatch `Handler` that mirrors the wire-format contract of weft core's `internal/plugin.ToolsHandler`, but does not import it — re-declaring the invocation type plugin-side keeps the dependency arrow correct (a plugin depends on weft only via `core/plugin`).
- **Service layer duplicated.** An installed plugin declares its own `TaskService`, `DesignService`, etc. interfaces and impls; it cannot import weft-local's services because the bounded contexts differ (e.g. a remote backend vs SQLite local).

These costs are accepted because plugin replacement matters more than DRY. The duplicated gate *logic* across plugins stays — that duplication is the contract.

## What is shared

- **`wefthq.dev/weft/sdlc-contract`** — canonical lifecycle YAMLs (data only, stdlib-only). The four SDLC workflow definitions cannot fork. See [sdlc-contract/README.md](../sdlc-contract/README.md).
- **`core/process`** — `ProcessDefinition`, `StateMachine`, schema validation. Both plugins parse YAML through this.
- **`core/transition`** — the gate runner. Both plugins invoke `transition.Run` with their own gate maps.
- **`core/gate`** — `Gate`, `GateFunc`, `StageOutput`, `Violation` types. The typed contract that gate functions implement.
- **`core/plugin`** — plugin protocol, `ConfigSnapshot`, `MatchesConfig` for `activate_when`. Both transports use this.
- **`tools/gen-lifecycle`** — domain-free generator. Both plugins point it at the same YAMLs and write into their own model packages.

Anything shared lives in `core/`, `sdlc-contract/`, or `tools/`. Anything domain-specific lives in the plugin.

## How the swap works (v7 P4)

`PluginManager.Reconcile(snapshot)` is the single authoritative entry point for changing component ownership. It runs serialized per-manager via a package-level `reconcileMutex` so two overlapping flips (e.g. simultaneous set-mode calls) cannot interleave their planning and transition steps.

Reconcile pass:

1. Snapshot every plugin's manifest, extract its declared components.
2. For each canonical component in `reconcileComponents` (`gates`, `review`, `resources`, `storage`, `patterns`, `quest`, `auth`, `meta`, `daemon`, `sync`, `workspace`), filter to plugins whose `activate_when` predicate matches the current `ConfigSnapshot`. (`tools` is **not** a reconciled component — the active bundle's tool catalog is owner-gated by "plugin owns at least one reconciled component" in `internal/app/app_bundles.go`, then deduped by the same source rank, rather than reconciled as its own component.)
3. Pick the winner by source rank (project > user/installed > embedded > bundled). Within an equal rank, **`auth` only** prefers a plugin whose manifest declares `consumes_credentials` (see below); **`review` only** prefers more declared gate types (`handles_gate_types`, else legacy `config.types`); remaining ties fall through to an alphabetical name comparison. Either way a tie emits a WARN log naming the runners-up and the `deciding_rule` that settled it.
4. Run deactivations on losers BEFORE publishing the new ownership map — a mid-reconcile observer of `OwnerForComponent` never sees an entry pointing at a plugin whose component has already been torn down.
5. Run activations on winners; on failure, drop that component from the published map so callers never route to a half-up plugin.
6. Refuse an activated review owner declaring zero gate types with a typed error ([ADR 0008](adr/0008-review-owner-ranks-by-declared-gate-types.md)), while still publishing ownership. No review declarer is unchanged.
7. Publish the new ownership map and notify `OnOwnershipChange` listeners outside `pm.mu` so they can safely call back into manager APIs.

### Why `auth` does not tie-break alphabetically

`BuildPluginEnvironment` (`internal/plugin/plugin_env.go`) deliberately withholds the operator's credentials from any plugin whose manifest does not declare `consumes_credentials: true`. A plugin the host refuses to credential cannot answer authentication questions — it can only ever report "no session".

Resolving `auth` alphabetically therefore let a credential-less plugin win the component and make `weft auth status` print a flat, false `Not logged in.` on a machine that had valid stored credentials, sending the reader to the wrong subsystem. Since `ComponentRouter.RouteAuth` routes to the single owner, that one decision governs every auth query.

The discriminator is scoped to `auth` alone and is deliberately narrow: it sits *below* source rank (precedence still wins outright) and *above* the name comparison (which still settles the case where both or neither plugin consumes credentials). It is not applied to any other component — widening it would flip `review` ownership away from a dedicated review plugin, and `config`/`meta` ownership has no routed consumer to affect.

The MCP tool catalog listener (in `internal/app`) reacts to ownership changes by:

1. Calling `ToolsHandler.UnregisterOwner(oldOwner)` to drop the loser's tools.
2. Calling `ToolsHandler.RegisterOwned(newOwner, name, dispatch)` for each tool the new owner declares.
3. Calling the MCP server's `SetTools` to publish `notifications/tools/list_changed` per the MCP spec.

The owner-aware tools handler (`tools_handler.go`) enforces single-registration-per-name-per-owner. `RegisterOwned` rejects duplicate names (different owner) loudly. `ReplaceOwned` is restricted to the registering owner. `UnregisterOwner` removes only that owner's tools and preserves in-flight invocations until they return.

This replaced a historic hard-coded plugin-name constant, which was a latent bug — the literal never matched the installed plugin's real name, so the cleanup quietly never ran. The new path is plugin-name-agnostic: whichever plugin's `activate_when` predicate matches the new mode wins, regardless of name.

## A plugin as a standalone slice

An installed SDLC plugin assembles itself entirely from its own service
contracts — its own project/release/epic/journey/task/design/gate/dependencies
services, its own `tools` component, and its own component handlers registered
with the stdio dispatch loop. It depends on weft only via `core/`. Composition
tests should dispatch one call per service through a fake backend executor to
prove the wiring is real — not a fall-through to a stub. This guards against the
silent-fallback bug class where per-tool tests prove the wired path works but
never prove that production actually wires it.

## Divergence registry

A plugin's tools surface may diverge from weft-local in known places (e.g. a
plugin's `tasks` tool may expose fewer actions, or consolidate hierarchy
management into project-scoped actions instead of per-entity get/delete). A
plugin should track such divergences in its own allowed-divergences registry,
each entry carrying a decision reference and rationale, and enforce it with a
parity test so any unlisted shape difference fails the build. Adding a divergence
without a corresponding decision is a process error; remove an entry once the
underlying divergence is reconciled.

| Behaviour | Local mechanism | Cloud comparison | Decision and conformance evidence |
| --- | --- | --- | --- |
| Design review approval and upgrade cutover | Structural review is state-neutral. Independent agent/human attestation of the current passing receipt atomically approves the design and advances the task. Migration 58 freezes qualifying already-approved in-flight revisions as legacy_grandfathered; new work/revisions need attestation. Manual approval and operator override remain distinct and fail closed until override audit validation exists. | Cloud judges design content; no cloud code or judging contract is changed. Local declarations do not claim equivalent reviewer quality. Code-review attestation is deferred. | Operator independent-review and migration-time cutover decisions (2026-10-11); [local design attestation](architecture/local-design-attestation.md). Contract tests: TestDesignAttestMCP_RealAndLazyReadback, TestDesignAttestMCP_UpgradeGrandfatherReadback, TestApprovedDesignIfRequired_MigrationGrandfatherBothArms, TestDesignAttestationCLI_RealPluginContracts and TestDesignAttestationE2E. |


## v7.1 neutrality cleanup

The v7 deferred bridge was removed in v7.1:

- `internal/plugin/cloud_gate_router.go` was replaced by `internal/plugin/gate_router.go`, which routes an opaque `input` envelope to the active `review` component and decodes the generic `core/result.Result` response.
- `internal/plugin/sse.go` no longer merges provider-specific usage events into gate responses; non-terminal SSE frames stay callback-only.

`make lint-core-purity` now rejects provider-protocol vocabulary in scanned core paths, including JSON tags, semantic comments, and string literals such as `project_data`, `submitted_files`, `file_content`, `gate_hydration_mode`, `review-service`, and collaboration-finding projections. Provider-owned protocol details belong in the plugin that owns that protocol.

## Canonical gate + state contract

An installed SDLC plugin should read the canonical SDLC YAMLs from `sdlc-contract`
rather than shipping its own copies, and register gates with the canonical
underscored vocabulary (`code_review`, `plan_review`, `design_review`,
`release_shipped`). It should accept only the canonical state sets on the wire,
translating any deprecated values on inbound and normalizing deprecated stored
rows on outbound. A schema/handler parity test should enumerate each tool's
advertised action enum and assert the live handler dispatch table matches, so
silent contract drift fails CI.

## See also

- [architecture.md](architecture.md) — full weft architecture, including the lifecycle YAML SoT arc.
- [sdlc-contract/README.md](../sdlc-contract/README.md) — canonical SDLC YAMLs, why subdir module.
- [internal/plugin/](../internal/plugin/) — ownership map, Reconcile, owner-aware ToolsHandler, ModeChangeReconciler.
