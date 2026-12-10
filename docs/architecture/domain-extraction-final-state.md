# Domain Extraction — Final State (v8.3-v8.8)

> **Historical — v8.3–v8.8 release train.** This records the architecture as it
> stood when the domain-extraction train closed. It is **not** a description of
> the current tree: several packages it names as live have since been deleted or
> moved, and some of its ownership statements conflict with the current
> capability matrix (Quest is one example). For
> present-tense ownership read the capability matrix in
> [`plugin-equivalence.md` § Capability ownership boundaries](../plugin-equivalence.md#capability-ownership-boundaries)
> and the root [`AGENTS.md`](../../AGENTS.md); for the entity-vertical technique
> see [`v9-entity-vertical-pattern.md`](./v9-entity-vertical-pattern.md).

The v8.3 through v8.8 release train completed weft's transition from an
SDLC-shaped host into a **domain-neutral workflow runner**. This document
records the shipped architecture: which packages are domain-free, which
packages own SDLC vocabulary, and which contracts let the host orchestrate
plugins without importing them.

Once v8.8 enforced the purity hard gate (PR #417),
the core is in **domain-extraction lockdown mode**: regressions are blocked
at `make lint-core-purity` and a small, named allowlist captures the
surviving exemptions.

## Train summary

| Release | Phase | Scope |
|---------|-------|-------|
| v8.3 | Foundation | Neutral entity / routing / knowledge contracts; 273-hit baseline inventory; extended purity report mode |
| v8.4 | Review + provider extraction | Review DTOs, gate formatting, and provider payloads out of host paths; `SDLCDesignEnforcer` deleted |
| v8.5 | Entity provider facade | Plugin-owned entity providers; `pluginadapter` shim wired through facade; knowledge made ontology-neutral |
| v8.6 | CLI/MCP plugin migration | `tasks`, `releases`, `designs`, `projects`, `epics`, `journeys`, `code`, `knowledge` commands moved to plugin-owned tool handlers via `internal/cli/pluginproxy/` |
| v8.7 | Worker / daemon isolation | Daemon queue views routed through plugin providers; `ScopeProvider` extracted to remove final `ReleaseChecker` SDLC coupling |
| v8.8 | Hard-gate lockdown | Purity scan expanded to full host surface; v7/v8 migration allowlists removed; cancellation/cleanup polish |

The predecessor v7 P1-P6 arc covered lifecycle YAMLs and plugin-equivalence.

## What "domain-neutral core" means now

The host orchestrates **plugins** that own domains. The host owns:

- **Process state machines** (`core/process`, `core/transition`) — YAML-driven
  state, transition, and gate runner. No task/release/design vocabulary.
- **Gate execution shell** (`core/gate`) — typed `Gate`, `GateFunc`,
  `StageOutput`, `Violation`, `Result`. Plugins implement domain gates that
  satisfy this contract.
- **Executor framework** (`core/executor`, `internal/executor`) — pluggable
  adapters (claude, codex, stdio, custom). Provider telemetry is opaque
  metrics; no SDLC review vocabulary leaks here.
- **Worker loop** (`core/worker`, `internal/worker`) — lease,
  claim, dispatch, drain. No SDLC entity types.
- **Plugin transport** (`internal/plugin`, `core/plugin`) — stdio JSON-RPC,
  ownership map, ConfigSnapshot, `Reconcile`. Plugin-name-agnostic.
- **CLI + MCP wire surface** (`internal/cli`, `internal/cli/pluginproxy`,
  `internal/mcp`) — cobra root, JSON-RPC envelope, schema-driven proxies that
  route to plugin tool handlers without importing plugin domain code.
- **Generic host services** (`internal/app`, `internal/authconfig`,
  `internal/capability`, `internal/config`, `internal/contracts`,
  `internal/daemon`, `internal/entityservice`, `internal/install`,
  `internal/pluginruntime`, `internal/provenance`, `internal/scripts`,
  `internal/servicetest`, `internal/sync`, `internal/taskevents`,
  `internal/testutil`).

The host does **NOT** own:

- Domain entities (Task, Release, Design, Project, Epic, Journey, Decision,
  Quest, Strand, ReviewResult, WorkSession, …). These belong to plugins.

  > **Current-tree correction.** Quest and Strand are **not** plugin-owned: core
  > owns `.weft/quest.db` outright, and Quest is a core capability with plugin
  > *sinks* — see [`plugin-equivalence.md` § Capability ownership boundaries](../plugin-equivalence.md#capability-ownership-boundaries)
  > and [`internal/quest/AGENTS.md`](../../internal/quest/AGENTS.md). The entry
  > above is retained as the v8.8 record.
- Domain services (`TaskService`, `ReleaseService`, `DesignService`, …).
  These belong to plugins.
- Domain storage tables and schemas. SQLite DDL for SDLC entities lives in
  `plugins/weft-local/internal/storage/sqlite/`; an installed storage plugin
  owns its own backend shapes.
- SDLC vocabulary in process literals (`software-engineering`,
  `acceptance_check`, `approved_design_if_required`, `needs_design`,
  `design_ready`, `ready_for_implementation`). These are owned by plugin
  manifests and `sdlc-contract` YAML.
- Knowledge ontology. The `knowledge` component contract is core-generic;
  plugins own the entity types, taxonomy, and content shape they record.
- Review pipeline types (`Pipeline[T]`, `Gate[T]`, `Finding`, `Score`,
  `DeriveDisposition`). These live in `plugins/weft-local/internal/review/`.

## Knowledge is core-generic; plugins own domain ontologies

The knowledge surface is a **generic primitive** in core: it provides an opaque
record/search component contract that plugins satisfy with their own entity
and ontology shapes. The host does not encode "decisions" or
"design-context" semantics — those are SDLC plugin concerns. See
[`docs/specs/v8.3-knowledge-surface-contract.md`](../specs/v8.3-knowledge-surface-contract.md)
for the contract surface and
[`docs/design/v8.5-knowledge-ontology-neutral.md`](../design/v8.5-knowledge-ontology-neutral.md)
for the v8.5 ontology-neutrality work.

## Final purity inventory (post-v8.8 hard gate)

After v8.8 the `make lint-core-purity` hard gate scans the directories listed
below. **The current scope is machine-read, not this prose:** the single list at
[`tools/lint-core-purity/host-scan-dirs.txt`](../../tools/lint-core-purity/host-scan-dirs.txt)
is read by both the import gate and the AST/vocabulary gate, and both
`CONTRIBUTING.md` § Core domain neutrality and the guard itself defer to it. The
paths below are the v8.8 record; the four extraction-target paths marked
*(removed since)* no longer exist.

- `cmd/weft`
- `core/...`
- `internal/app`, `internal/authconfig`, `internal/capability`,
  `internal/config`, `internal/contracts`, `internal/daemon`,
  `internal/entityservice`, `internal/executor`, `internal/install`,
  `internal/mcp`, `internal/plugin`, `internal/pluginruntime`,
  `internal/process`, `internal/provenance`, `internal/scripts`,
  `internal/servicetest`, `internal/sync`, `internal/taskevents`,
  `internal/testutil`, `internal/worker`

The dry-run report mode (`go run ./tools/lint-core-purity -mode=report
-scope=full-host -format=markdown`) additionally inspects the
extraction-target surface — packages that still legitimately carry domain
imports because they are *headed for* a plugin home in a follow-on train:

- `internal/cli`
- `internal/model` — **(removed since)**
- `internal/service`
- `internal/storage` — **(removed since)**
- `internal/wire` — **(removed since)**
- `pkg/c2`
- `plugins/weft-local/sharedhandlers`
- `pkg/storage` — **(removed since)**

These packages are **not** silently exempt: they sit outside the hard-gate
scope on purpose, and the dry-run report inventories every domain import they
still hold. The number trends only down.

### Hard-gate violations (allowlisted)

A small, justified allowlist documents structural exemptions inside the
hard-gate scope:

- **`core/executor/runtime_metrics.go`** — `ProviderMetrics` carries
  provider-reported token counts as engine telemetry. Marked
  `provider-telemetry-token-counts-not-cost-shape`. These are opaque counts;
  cost shape (`Usage{PromptTokens, CompletionTokens, CostUSD}`) is forbidden.
- **`core/executor/checkpoint.go` and `core/executor/runtime.go`** — generic
  executor checkpoint/result wire fields that predate the v7.1 provider
  vocabulary guard. Marked `generic-gate-checkpoint-wire-field` and
  `generic-executor-provider-telemetry`.
- **`core/worker/plugin_registration_test.go`** — **(removed since)** test-only
  registration of the local SDLC plugin's workflows; the file no longer exists
  in the tree (the plugin lives under `plugins/weft-local/`). Marked
  `test-only-default-plugin-wiring`.
- **`internal/app`, `internal/mcp`, `internal/pluginruntime`,
  `internal/servicetest`, `internal/sync`** — files carrying legacy
  SDLC/domain/plugin imports tracked by per-line entries in
  `tools/lint-core-purity/testdata/allowlist-internal-*.txt`. Each entry has
  a justification comment in the allowlist file. The allowlist is monotonic:
  new exemptions need a tracking task and a removal plan.

Inline allowlist markers (`// purity-allow:<short-reason>`) surface every
exemption in the PR diff. Reason text must be non-empty.

### Dry-run extraction-target inventory

> **Snapshot at v8.8 close.** These counts (and the package names inside them)
> describe the tree as it was then; `internal/model`, `internal/storage`,
> `internal/wire` and `pkg/storage` have since been deleted (see
> [`AGENTS.md`](../../AGENTS.md) — host SDLC infrastructure was deleted in v9.x),
> so the figures below are history, not a standing measurement.

The dry-run report at the time v8.8 closed shows **192 violations** across
the full host scope: 35 hard-gate (all allowlisted), 157 extraction-target.
Of the extraction-target findings:

- **149 domain imports** (`internal/model`, `internal/service`,
  `internal/storage`) from `internal/cli`, `internal/service`, and
  `internal/storage/sqlite` files that have not yet been moved to
  `plugins/weft-local/`. These remain because the bundled SDLC plugin and
  the legacy host service layer still co-exist during the transition; the
  hard gate keeps the leak from spreading further while a future train
  finishes the move.
- **8 plugin-implementation imports** from CLI bootstrap/daemon paths that
  legitimately reference `plugins/weft-local` for embedded composition.
  These are routing concerns rather than domain leaks.
- **2 provider-payload JSON tags** and 21 provider-vocabulary comments in
  generated client code (`pkg/c2/gen/client.go`). Generated artifacts; will
  re-generate clean once the source contract drops the vocabulary.
- **1 process-literal string** in `internal/model/task_lifecycle_generated.go`
  — the `"software-engineering"` process name. This is owned by the SDLC
  plugin/contract and the legacy generated artifact will be retired alongside
  the model relocation.

The remaining migration owners are tracked as ongoing backlog. The point of
hard-gate enforcement is that the **set only shrinks**.

## How to extend the guard

**Current:** the shared host-scan scope is a single file,
[`tools/lint-core-purity/host-scan-dirs.txt`](../../tools/lint-core-purity/host-scan-dirs.txt),
read by both the import gate (`internal/scripts/lint-core-purity-imports`) and the
AST/vocabulary gate (`tools/lint-core-purity`) — add a new domain-free package
**there**, not to a `hardGatePaths` slice (that symbol does not exist).

When a new package becomes domain-free, add it to the hard-gate scope:

1. Add the path to `tools/lint-core-purity/host-scan-dirs.txt` (one repo-relative
   directory per line).
2. Run `make lint-core-purity` and address any remaining violations or
   document them with a justified inline `// purity-allow:` marker.

This document is a historical record, not a maintenance target: never update it
to track a scope change.

When a new domain vocabulary token should be banned (struct field, JSON tag,
literal, comment, identifier), add it to the corresponding rule set in
`tools/lint-core-purity/`. Walker unit tests live alongside.

## Related documents

- [`architecture.md`](../architecture.md) — full weft architecture,
  layered overview, gate system, plugin equivalence
- [`plugin-equivalence.md`](../plugin-equivalence.md) — what each SDLC plugin
  owns, the divergence-registry pattern, cost of equivalence
- [`docs/specs/v8.3-entity-resource-contract.md`](../specs/v8.3-entity-resource-contract.md)
  — neutral entity contract
- [`docs/specs/v8.3-cli-mcp-routing-contract.md`](../specs/v8.3-cli-mcp-routing-contract.md)
  — neutral routing contract
- [`docs/specs/v8.3-knowledge-surface-contract.md`](../specs/v8.3-knowledge-surface-contract.md)
  — neutral knowledge surface
- [`docs/specs/v8.6-plugin-command-migration.md`](../specs/v8.6-plugin-command-migration.md)
  — per-command CLI migration pattern
