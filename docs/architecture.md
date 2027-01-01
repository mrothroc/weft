# Weft Architecture

## Design Philosophy

- **Pristine** -- showcase-quality code that earns trust at first glance
- **Idiomatic Go** -- standard library conventions, no unnecessary abstractions
- **Simple** -- YAGNI ruthlessly, only add complexity when the feature demands it
- **Well-tested** -- unit, integration, and E2E tests for every entity
- **Mistake-proofing** -- prevent foreseeable mistakes at the owning effect boundary;
  distinguish prevention, detection and advice: [poka-yoke guidance](architecture/mistake-proofing.md).

## Stages, artifacts and gates

- **Workflow definition** — a graph of **stages** and transitions, with gate
  bindings and preconditions, parsed from lifecycle YAML. A stage carries its
  execution settings, prompt and, when it publishes output, its artifact
  declaration.
- **Stage** — a graph node, written under the YAML `states` key, that may run an
  engine with its own execution settings and session affinity. "Stage" always
  names a workflow graph node; "run state" names one instance's durable state.
- **Artifact** — a named file a stage declares in `outputs`, paired with an
  `artifact_hook` for publication ([ADR 0023](adr/0023-engine-artifact-write-authority.md)).
  The engine writes the declared workspace file; the runner collects and
  publishes it, and core treats its bytes and plugin lifecycle policy as opaque.
- **Gate** — a check bound to a transition that judges a stage output through
  `core/gate.StageOutput{Stage, Data, Artifacts}` and returns a per-gate result
  and violations.
- **Run** — one instance of a workflow for a task or a taskless prompt.
- **Run state** — the durable facts of a run, split by owning bounded context
  because core owns no domain. Task status belongs to the active storage plugin
  and changes only through typed commands and one compare-and-swap path
  ([Task mutation](architecture/task-mutation.md)). The run state record in
  `daemon.db` holds session affinity, stage visits, range hand-off and frozen
  stage settings ([Stage execution settings](architecture/stage-execution-settings.md)).
  The lease is a token plus generation ([Worker lease lifecycle](architecture/worker-lease-lifecycle.md)).
  Published artifacts belong to the artifact-hook contract ([Stage artifact
  hooks](architecture/stage-artifact-hooks.md)); gate evaluations, revision
  budget and the single terminal report belong to the runner contract
  ([Runner terminal, retention and revision contract](architecture/runner-contract.md)).

The YAML key `states` names stages, not task statuses; a stage can project onto
an entity status through plugin-owned projection.

**What gates read.** No gate bound in the bundled plugin or core today reads
declared stage artifacts or `StageOutput.Artifacts` directly. Declared files
reach later gates through the artifact hook, which publishes them into
plugin-owned store records. Store-record gates — the plugin's transition and
lifecycle handlers and store-backed review paths — read records through evidence
their callers build before `transition.Run` or provider evaluation. `--evidence`
JSON is read by catalog/runtime gates on the `gates` surface and by review
providers on the `review` surface when run with `weft gate run`; in a worker run
those gates instead receive the serialized `WorkflowGateInput` (workspace,
task context, engine output) and inspect the workspace. `weft gate run --help`
prints each gate's evidence contract from the plugin catalog; do not copy a
per-gate table here.

**Composition in core.** Every gate bound to a transition must allow, evaluated
in YAML order; `RunResult.Merge` keeps a later pass from reversing an earlier
rejection. Each binding controls how to handle an unavailable gate.

<!-- weft:generated id=gate-policy-composition -->
`on_unavailable` accepts exactly `escalate | fail | pass | allow_if_unresolved`; absent means `escalate`.
<!-- /weft:generated id=gate-policy-composition -->

At validation time, `allow_unresolved` tolerates an absent declaration without
skipping the membership check. The worker's full-run automatic path and
`transition.Run` agree on gate composition after the prerequisite fix (PR #136,
commit `bd1506587`), pinned by `TestFullRunAutomaticGateSequence` in
`core/worker/workflow_automatic_test.go`. Plugins may own richer composition
inside one gate, such as review aggregation; that is plugin policy, not core
composition. Authoring, binding validation and runtime unavailability are
described in [Gate authoring surfaces](architecture/gate-authoring-surfaces.md).

## Platform Identity

Weft is a **general-purpose AI agent orchestration platform**. The SDLC workflow (releases, designs, code review) is the default plugin — one domain among many. The platform composes stages that run executors, the artifacts each stage declares, gates bound to transitions, and a plugin system that bundles workflows, gates, docs and executors as stdio binaries:

The same stage, artifact, gate and executor pattern works for any domain:

- **ML experiments**: `designed → validated → submitted → running → completed`. Gates check forward pass, param budget, BPB range. Executor submits to RunPod.
- **Data pipelines**: `queued → validating → transforming → loaded → verified`. Gates check schema, row counts, referential integrity. Executor runs dbt/Spark.
- **DevOps**: `planned → provisioning → deployed → smoke_tested → live`. Gates check Terraform plan, health endpoints, canary metrics. Executor runs kubectl/terraform.

Users define custom workflows via `.weft/process.yaml` — no Go code required. Plugins extend the platform with domain-specific gates, executors, and documentation. See `weft docs get --topic custom-workflows` for the full YAML schema.

## Layered Architecture

Weft is a domain-neutral workflow runner. The host (`cmd/weft`, `internal/cli`,
`internal/mcp`, `internal/plugin`, `internal/app`, `internal/process`,
`internal/daemon`, `internal/executor`, `core/*`) is SDLC-free: it owns the
plugin protocol, the cobra/MCP wire surface, the process state machines, the
gate runner, and the worker loop. SDLC vocabulary
(task / release / design / project / epic / journey / decision / review /
domain-knowledge) lives in plugins (`plugins/weft-local/` and any
installed storage/review plugin) — including their own storage, services,
schemas, and handlers.

The domain-extraction work is complete (see
[`architecture/domain-extraction-final-state.md`](architecture/domain-extraction-final-state.md)). The core is now in **domain-extraction lockdown mode**:
`make lint-core-purity` scans the full host package set as a hard gate, and
the surviving allowlist captures only structural exemptions with inline
`// purity-allow:<reason>` markers. The shipped surface, scope list, and
extraction-target inventory live in
[`architecture/domain-extraction-final-state.md`](architecture/domain-extraction-final-state.md).
Knowledge is core-generic — plugins own their domain ontologies (per
[`v8.5-knowledge-ontology-neutral.md`](design/v8.5-knowledge-ontology-neutral.md)).

```
cmd/weft/main.go              Entry point (thin: sets log output, calls cli.Execute)
       |
internal/app/app.go           Composition root (wires plugins -> active bundle -> proxies)
       |
  +---------+---------------+
  |                         |
internal/cli/             internal/mcp/
  Host-only cobra            Host-only MCP envelope, plugin tool catalog
  (root, config, auth,       (notifications/tools/list_changed on mode flips)
   docs, daemon, ...)        |
  +                          +
  internal/cli/pluginproxy/  internal/mcp/plugin_tool.go
  Schema-driven cobra        Schema-driven JSON-RPC dispatch
  wrappers per plugin tool   to the active plugin transport
          |                          |
          +------------+-------------+
                       |
                 plugin.Transport (stdio JSON-RPC)
                       |
  +-----------------------------------+-----------------------------------+
  |                                                                       |
plugins/weft-local/ (bundled, stdio subprocess)      an installed plugin (separate binary)
  handlers_*.go          — tool dispatch (weftlocal)    tools handler
  internal/service/      — SDLC business logic         service impls
  internal/storage/      — SQLite                      its own storage backend
  internal/gates/        — deterministic SDLC gates    its own gate implementations
  internal/model/        — SDLC domain types           its own domain types
```

There are no host-owned parent commands for plugin tools: `weft tasks`,
`weft releases` and the rest, with their action subcommands (`list`, `get`,
`create`, `claim`, `complete`, …), come from the active plugin via
`pluginproxy.Register`. A host-owned static subcommand such as `tasks watch`
declares itself with `pluginproxy.RegisterStaticSubcommand("tasks", …)` and is
attached to the proxy-built parent. See
[`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md)
for the per-command migration pattern.

### Dependency Rules

- Host packages (`cmd/weft`, `internal/cli`, `internal/mcp`, `internal/app`,
  `internal/plugin`, `internal/process`, `internal/daemon`, `internal/executor`,
  `core/*`) are domain-neutral. They may not import `internal/model`,
  `internal/service`, `internal/storage`, `internal/review`, `internal/gate`,
  `sdlc-contract`, or any `plugins/*` package. `make lint-core-purity` enforces
  this.
- `core/gate` provides the typed, domain-free gate contract used by
  `transition.Run` and the MCP gate handler.
- Plugin packages (`plugins/weft-local/internal/*`) own model + storage +
  service + tool handler + gate functions for their domain. They depend on
  `core/*` and `sdlc-contract/` for shared primitives.
- `internal/cli` reaches the plugin only through the generic `pluginproxy`
  package + `plugin.Transport`; it never imports plugin domain code.
- `internal/mcp` reaches the plugin only through the active tool catalog wired
  by `internal/app` from `app.SelectActiveBundleTools`; it never imports
  plugin domain code either.
- `app` depends on everything generic (composition root) and imports no plugin
  package: the local plugin is bundled and driven over stdio like any other (see
  [architecture/bundled-plugins.md](architecture/bundled-plugins.md)). Its
  core-purity allowlist is empty and the exit gate forbids a new composition
  exemption.
- `cmd/weft` depends only on `internal/cli`.

### Key Additional Packages

| Package | Role |
|---------|------|
| `core/gate/` | Domain-free gate contract (`Gate`, `GateFunc`, `StageOutput`, `Violation`, `Result`) used by `transition.Run` and the MCP gate handler |
| `plugins/weft-local/internal/review/` | Plugin-internal review pipeline (`Pipeline[T]`, `Gate[T]`, `Finding`, `Score`, `DeriveDisposition`) — the typed shape used by design/plan/code review handlers |
| `plugins/weft-local/review/` | Public facade re-exporting the review primitives for cross-package use |
| `plugins/weft-local/storage/` | **Pure type-alias proxy** over `internal/storage` so packages outside the plugin's `internal/` tree can name the store interfaces and filter types by stable public paths. Defines **no** aggregate interfaces of its own — callers needing a subset declare their own narrow port (e.g. `queueFrontierStore`, `scopeStore`); callers needing the whole store use `storage.Store`. (The former `services` mega-facade and the `FullStore`/`SDLCStore`/`DecisionSearcher` aggregates were deleted in the R1 contraction.) |
| `plugins/weft-local/servicetest/` | **Test-only** host-visible construction seam exposing the service constructors/options host-package tests (`internal/mcp`, `internal/cli`, `internal/app`, `test/e2e`, `test/integration`) need to build real plugin services as fixtures — Go `internal/` visibility blocks them from importing `internal/service` directly. Production plugin code imports `internal/service` directly and must **not** import this package. |
| `plugins/weft-local/gates/design/` | Design document gate (required sections, depth, alternatives) |
| `plugins/weft-local/gates/plan/` | Plan/release gate (scope, sequencing, dependencies) |
| `plugins/weft-local/gates/code/` | Code review gates: `StaticGate` (deterministic); `EvaluateComplete` and the HIGH/CRITICAL veto for release-scoped reviews |
| `plugins/weft-local/internal/releasecode/` | Release-scoped code-review evidence: provider identity, file roster and hashes, commit binding; validated by the `release_shipped` gate |
| `plugins/weft-local/internal/gates/` | Shared deterministic SDLC gate implementations |
| `internal/daemon/fleetssh/`, `internal/daemon/poolstore/` (enrollments) | Self-hosted worker fleet: pinned SSH sessions, the no-lease readiness proof, and the enrollment store behind `weft worker fleet`. See [fleet enrollment](architecture/fleet-enrollment.md). |
| `internal/capability/` | Capability registry with data-residency trust levels (`local`: data stays on the machine; `cloud`: data may leave it); a same-name capability resolves by plugin source precedence ([bundled-plugins.md](architecture/bundled-plugins.md#3-capability-registry-resolution)) |
| `internal/freshness/` | Host binary-freshness vocabulary (states, reason codes, modes): the single source that `internal/mcp` and `internal/cli/plugincheck` emit from, guarded by `lint-freshness-vocab` and scanned by `lint-core-purity`. See [`host-binary-staleness.md`](architecture/host-binary-staleness.md). |
| `internal/cli/pluginproxy/` | Schema-driven cobra wrappers for plugin-declared tools (`Register`, `mergeIntoExisting`, OODA error envelope). See [`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md). |
| `internal/cli/daemon_*_plugin_backend.go` | Host **neutral daemon backends** — implement the neutral daemon protocol ports (worker, scheduler queue/scope, preconditions, task-id lifecycle, retry) over the `daemon` component stdio protocol with no plugin types in signatures. The daemon (`daemon_{worker,scheduler,runtime}.go`) drives the SDLC plugin entirely over the wire. See [`docs/architecture/daemon-stdio-protocol.md`](architecture/daemon-stdio-protocol.md). |
| `internal/mcp/docs/` | Embedded host process docs (mode, plugin install, daemon basics). Plugin-shipped topics (SDLC lifecycle, design documents, agent supervision, …) ship from `plugins/weft-local/docs/` and are delivered via `docs action=get topic=<name>`. |

## Adding a New SDLC Entity (Plugin-Owned)

SDLC entities (projects, tasks, releases, designs, epics, journeys, decisions)
are owned by the SDLC plugin, not by the host. For `weft-local` (in-repo),
that means `plugins/weft-local/internal/{model,storage,service}/` plus tool handlers at the plugin root (`plugins/weft-local/handlers_*.go`)
plus a JSON tool schema at `plugins/weft-local/schemas/<tool>.json`. Host
files in `internal/cli`, `internal/mcp`, or `internal/service` are not the
right place for new SDLC entities — `make lint-core-purity` rejects domain
imports from there.

For a new generic host command (mode flags, plugin install paths, MCP wire
envelopes, log lines), add a cobra command under `internal/cli/` and an MCP
tool under `internal/mcp/` directly — no plugin proxy needed.

The legacy "Adding a New Entity" pattern below documents the **plugin-side**
structure (under `plugins/weft-local/`); the field layout, storage shape,
service contracts, and JSON schemas are identical. The only differences from
the pre-v8.6 layout are:

- The MCP tool is declared by the plugin manifest (`plugins/weft-local/plugin.yaml`),
  with the schema in `plugins/weft-local/schemas/<tool>.json` rather than a
  Go `Definition()` method on a host MCP tool struct.
- Dispatch goes through the plugin's registered handlers
  (`plugins/weft-local/handlers_*.go`, wired in `plugins/weft-local/plugin.go`
  via `registerHandler`); no host file calls the service directly.
- The CLI surface comes from `internal/cli/pluginproxy.Register` reading the
  same JSON schema and binding cobra flags per property; no
  `internal/cli/<entity>.go` is created in the host.

See [`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md)
for the full per-command migration checklist.

### The entity-vertical pattern (why the near-duplication is deliberate)

Every SDLC entity — task, release, design, epic, journey, project, decision —
is implemented as its own **entity vertical**: a parallel slice of code that
repeats the same eight-layer shape (model → storage interface → SQLite
implementation → service → tool schema + handler → CLI proxy binding → wiring →
tests). Reading `plugins/weft-local/internal/{model,service,storage/sqlite}/`
you will see `task.go`, `release.go`, `design.go`, `epic.go`, `journey.go`,
`project.go`, and `decisions.go` sitting side by side, each following the same
structure with different fields. **This near-duplication is intentional. Do not
"DRY" it away with a generic entity abstraction, code generation over a schema
registry, or reflection-driven CRUD.**

The verticals look similar today, but they are not the same entity wearing
different names — they diverge where it matters and are designed to diverge
further:

- **Independent lifecycles.** Each entity carries its own state machine and
  gate bindings (the lifecycle YAML source of truth described below). A task's
  transitions, a release's transitions, and a design's transitions are
  different graphs with different preconditions and review gates. A shared
  generic entity would have to encode every entity's lifecycle as data anyway,
  moving the complexity without removing it.
- **Divergent validation and derived state.** Services own entity-specific
  rules (e.g. a task auto-manages `completed_at` on status transitions; releases
  and designs have their own derived fields and dependency semantics). These
  are not uniform, so a single generic service would accrete per-entity branches
  — a `switch entityKind` maze that is harder to read and change than the flat,
  self-contained vertical it replaced.
- **Storage divergence and migrations.** Each entity's table shape, indexes,
  foreign keys, and optimistic-concurrency columns evolve on their own schedule.
  Keeping the SQLite implementations separate lets one entity's schema change
  without forcing a churn across all of them.
- **Localized blast radius.** A change to one vertical touches one entity's
  files and its own tests. Contributors and reviewers can reason about a single
  entity end-to-end without loading a shared framework into their heads, and a
  bug in one entity cannot silently regress the others.
- **Premature abstraction is the more expensive mistake here.** The duplication
  is shallow (mechanical, same-shaped code) while the *differences* are deep
  (lifecycle, validation, storage). Collapsing the shallow duplication would
  couple the deep differences behind indirection, which is exactly the trade
  weft has decided against.

If you are adding a new entity, copy an existing vertical and adapt it — that is
the supported path, and the numbered steps below walk through it. If you find
yourself wanting to eliminate the repetition with a generic layer, treat that as
a design signal to discuss first, not a cleanup to land unilaterally.

This is the same **per-entity-vertical** structure that the v9 extraction train
used to move all seven entities out of the host and into the plugin. The
mechanics, rationale, and lessons from that work — including why each entity was
kept as its own vertical rather than merged — are captured in
[`architecture/v9-entity-vertical-pattern.md`](architecture/v9-entity-vertical-pattern.md).

### 1. Model (`plugins/weft-local/internal/model/<entity>.go`)

```go
type Task struct {
    ID          string     `json:"id"`
    ProjectID   string     `json:"project_id"`
    Title       string     `json:"title"`
    // ...
    CreatedAt   time.Time  `json:"created_at"`
    UpdatedAt   time.Time  `json:"updated_at"`
}

type CreateTask struct {
    ProjectID   string  // required fields as plain types
    Title       string
}

type UpdateTask struct {
    Title       *string      // nil = don't change
    Status      *string
    CompletedAt **time.Time  // nil = don't change, *nil = clear, *value = set
}
```

**Rules:**
- Pointer fields in Update structs (nil = don't change, prevents zero-value clobbering)
- Double-pointer (`**time.Time`) for nullable timestamp fields that can be explicitly cleared
- JSON tags on all exported struct fields
- No methods on model types (logic goes in service layer)

### 2. Storage Interface (`plugins/weft-local/internal/storage/store.go`)

```go
type TaskStore interface {
    ListTasks(ctx context.Context, filter TaskFilter) ([]model.Task, error)
    GetTask(ctx context.Context, id string) (*model.Task, error)
    CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error)
    UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error)
    DeleteTask(ctx context.Context, id string) error
}
```

Add the new sub-interface to the composed `Store` interface.

**Rules:**
- Return `model.ErrNotFound` for missing entities (never `nil, nil`)
- Return `model.ErrConflict` on unique constraint or OCC violations
- Filter struct with zero values meaning "no filter"

### 3. SQLite Implementation (`plugins/weft-local/internal/storage/sqlite/`)

Create `<entity>.go` with package-level functions that accept `querier` interface:

```go
func listTasks(ctx context.Context, q querier, filter storage.TaskFilter) ([]model.Task, error)
func getTask(ctx context.Context, q querier, id string) (*model.Task, error)
func createTask(ctx context.Context, q querier, p model.CreateTask) (*model.Task, error)
func updateTask(ctx context.Context, q querier, id string, p model.UpdateTaskData) (*model.Task, error)
func deleteTask(ctx context.Context, q querier, id string) error
```

Then add delegation methods to both `SQLiteStore` and `txStore` in `sqlite.go`. `SQLiteStore` delegates to `s.db`; `txStore` delegates to `t.tx`. Both call `maybeExport`/`maybeRemoveExport` after mutations.

Add table DDL to `schema.go` and bump `SchemaVersion`.

**Rules:**
- Optimistic concurrency: `UPDATE ... WHERE id = ? AND updated_at = ?`, return `model.ErrConflict` on 0 rows
- Use `isFKConstraintError()` and `isUniqueConstraintError()` from `errors.go` for typed error detection
- Generic FK error messages (SQLite can't disambiguate which FK failed)
- Timestamps generated in Go, not SQLite defaults, and formatted with `core/timefmt.Format` — **never `time.RFC3339Nano`**, which emits variable-width strings and makes lexical `ORDER BY` disagree with chronological order. See [timestamp encoding](architecture/timestamp-encoding.md)
- Nullable columns use `sql.NullString` in `scan` functions

### 4. Service (`plugins/weft-local/internal/service/<entity>.go`)

```go
type TaskService struct {
    store storage.TaskStore
}
```

**Rules:**
- Owns validation (required fields, enum values)
- Both the tool handler (CLI proxy + MCP dispatch enter through the same
  registered handlers in `plugins/weft-local/`) and the plugin's gate runners
  call the same service methods
- Never accesses the database directly
- Auto-manages derived fields (e.g. `completed_at` based on status transitions)

### 5. Tool schema + handler (`plugins/weft-local/schemas/<tool>.json` + `plugins/weft-local/handlers_<tool>.go`)

The schema is the single source of truth for both the CLI proxy and the MCP
catalog. Cobra flag names + MCP `arguments` JSON keys both come from
`properties` (after `mcp.FlattenPluginSchema` strips any `oneOf`/`anyOf`
combinators). The handler registers one closure per `{tool, action}` pair via
`registerHandler`, which unmarshals and validates the request before calling
the service.

```go
// plugins/weft-local/handlers_core.go (package weftlocal)
registerHandler(p, "tasks", "list", "task",
    func(ctx context.Context, req taskParams) (HandlerResult, error) { ... })
```

**Rules:**
- Action-based dispatch (`switch on args.Action`); each branch validates
  required fields and returns OODA-shaped errors (`INVALID_PARAMS`,
  `NOT_FOUND`, etc.) per
  [`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md)
  §6.
- Result is `json.RawMessage`. The MCP proxy forwards the content as supplied
  by the plugin. CLI object output adds serving identity and renders mapped
  guidance commands for the CLI.
  [CLI JSON output](architecture/cli-json-output.md)
- Cross-action shared helpers live in the `weftlocal` package alongside the
  handlers — `mapError` in `plugins/weft-local/plugin.go`, result encoding
  (`result`, `marshalResult`) in `plugins/weft-local/handlers_encoding.go`.

### 6. CLI surface (auto-generated by `internal/cli/pluginproxy`)

There is no per-entity file under `internal/cli/<entity>.go` to add. The
proxy reads the schema at startup and binds:

- one parent cobra command per tool (`weft tasks`),
- one subcommand per `action` enum value (`weft tasks list`, …),
- one typed flag per non-`action` property (`--title`, `--status`, …),
- a single `--json` flag for any property whose type is `object` or `array`.

Host-owned static subcommands (for example `tasks watch`) register through
`pluginproxy.RegisterStaticSubcommand` and are attached to the proxy-built
parent; when a parent command already exists, the proxy merges the plugin's
action subcommands into it without overwriting the static children.

### 7. Wiring (plugin manifest + `internal/app`)

In the plugin, declare the tool in `plugins/weft-local/plugin.yaml` under
`components.tools` and route `tools.handle` to the new handler. The host's
`internal/app.SelectActiveBundleTools` picks the tool up automatically for
every mode whose `activate_when` matches.

No host code changes are needed unless the tool needs a non-default
`Component` (anything other than `tools`) — in which case the corresponding
component handler is also declared in the plugin manifest.

### 8. Tests

| Layer | Location | Package | Style |
|-------|----------|---------|-------|
| Storage | `plugins/weft-local/internal/storage/sqlite/<entity>_test.go` | `sqlite` (internal) | Real SQLite in `t.TempDir()` |
| Service | `plugins/weft-local/internal/service/<entity>_test.go` | `service` | Real SQLite store |
| Plugin handler | `plugins/weft-local/handlers_<entity>_test.go` | `weftlocal` | Exercises the registered handlers (`registerHandler` dispatch) end-to-end |
| Proxy registration | `internal/cli/pluginproxy/register_test.go` (extend) | `pluginproxy_test` | Asserts cobra surface from flattened schema |
| E2E CLI | `test/e2e/cli/<entity>_cli_test.go` or `test/e2e/cli_lifecycle/<entity>_cli_test.go` | `cli` or `cli_lifecycle` | Binary subprocess (exercises the proxy + plugin transport) |
| E2E MCP | `test/e2e/mcp/<entity>_mcp_test.go` | `mcp` | Binary subprocess + JSON-RPC |

## Schema Management

The schema is owned by the SDLC plugin (`plugins/weft-local/` for the bundled
local plugin; an installed storage plugin owns its own schema), not by the host.
The two core-owned stores (quest and the daemon escalation store) version
independently.

- `plugins/weft-local/internal/storage/sqlite/schema.go` holds the current DDL
  and the `SchemaVersion` constant, which is stamped in `_weft_meta` and bumped
  on every DDL change.
- On open, an older store is migrated in place for known version transitions
  (`schema_migrations*.go`), and some verification migrations also run at the
  current version on every open.
- Table rebuilds that copy rows must be guarded against dropped columns. Rules
  and traps: [`plugins/weft-local/internal/storage/sqlite/AGENTS.md`](../plugins/weft-local/internal/storage/sqlite/AGENTS.md).

## Design Enforcement Lifecycle

Tasks that require design review before implementation use the `needs_design` flag. This creates a gated workflow that prevents implementation from starting until a design is approved.

### Flow (weft-local)

```
todo ──(needs_design=true on create)──> needs_design ──(claim: design work)
                                           |
                                    designs action=create
                                           |
                                           v
                                      design_ready
                                           |
                                    designs action=review   (structural precondition:
                                           |                 no score, status_transition null,
                                           |                 task and design unchanged)
                                           v
                                    designs action=attest   (independent reviewer: not the
                                       /        \             design's author, not the claimant)
                                 APPROVED        NEEDS_REVISION
                                    |                  |
                                    v                  v
                    ready_for_implementation     needs_design (revise, review, attest again)
                                    |
                                    v
                         claimed → in_progress → completed
```

On weft-local, review checks structure, applies security heuristics, and looks
for references to matching human decisions in the task's project. It records a
receipt. The independent attestation moves the task, and the verdict binds that
design revision. Some providers approve directly from `designs action=review`.
Read the serving provider's `status_transition` and review disposition.
Detail: [local structural design review](architecture/local-structural-design-review.md),
[local design attestation](architecture/local-design-attestation.md).

### Creating a Design-Required Task

```
tasks action=create project_id="<id>" name="Build auth system" needs_design=true
```

The `needs_design` parameter on `tasks action=create` sets the task's initial status to `needs_design` instead of `todo`. The `NeedsDesign` field on `model.CreateTask` controls this.

### Enforcement Behavior

**Implementation cannot begin on a `needs_design` task until its design is approved.** Whether the task can be *claimed* first is the active workflow's decision: the default workflow marks `needs_design` as claimable design work (`executor_action: design`), so the agent that will implement the task claims it, writes the design under that claim and carries it through review and attestation. A caller that cannot resolve a workflow definition fails closed and refuses the claim. The bundled `weft-local` plugin has no configuration toggle for ordinary design admission (see [Enforcement settings](#enforcement-settings)).

The claim-time gate lives in the `needs_design` branch of `SDLCPrerequisitePolicy.CheckPrerequisites` in `plugins/weft-local/internal/service/prerequisite_policy.go`. `TaskService.Claim` invokes that policy when no process Orchestrator is configured; an embedder that wires an Orchestrator instead routes equivalent enforcement through process preconditions. The optional `DesignEnforcer` collaborator remains as an extension seam for additional claim rules.

### Enforcement settings

The bundled plugin enforces the ordinary design workflow without a runtime toggle.

- **No host config toggle.** `weft config set design.enforcement_enabled …` is rejected as an unknown config key — the key was never operable and has been removed.
- **No library disable knob.** The deprecated `weftlocal.WithDesignEnforcementEnabled`, `service.WithDesignEnforcement`, and `CheckDesignEnforcement` APIs have been removed. `NewSDLCPrerequisitePolicy` takes no enable argument (PR #1061), so the policy's `needs_design` branch is unconditional.

Ordinary approval advances the task to `ready_for_implementation` after a passing structural receipt and independent attestation. If review is unavailable, a local operator can use the [audited override](architecture/local-design-attestation.md#audited-operator-override) after dispatch ownership clears.
On weft-local, `force=true` on task `update` or `batch` can bypass checks for the status
write. This can skip the ordinary design workflow. An explicit `designs review` still runs
its rules. Other providers define transition overrides per action.

### Key Files

| File | Role |
|------|------|
| `plugins/weft-local/internal/model/task.go` | `NeedsDesign` field on `CreateTask`, `StatusNeedsDesign` constant |
| `plugins/weft-local/internal/service/prerequisite_policy.go` | `SDLCPrerequisitePolicy` and its fail-safe `needs_design` branch |
| `plugins/weft-local/internal/service/tasks.go` | claim-time policy gate |
| `plugins/weft-local/plugin.go` | plugin construction calls `buildServices`, which wires design enforcement ON |
| `sdlc-contract/docs/task-lifecycle.md` | Plugin-shipped docs for agents (delivered via `docs action=get topic=task-lifecycle`) |

## Lifecycle YAML Source Of Truth Arc

The status contract closed in stages. The underlying lesson was simple: when multiple files define the same lifecycle by hand, drift eventually becomes a production bug.

The terminal state of the arc is the `wefthq.dev/weft/sdlc-contract` subdir module. SDLC plugins import the four canonical SDLC YAMLs from that module — weft-local via `sdlccontract.MustRead(name)` — rather than shipping their own copies, so the canonical lifecycle vocabulary cannot drift between plugins. See [sdlc-contract/README.md](../sdlc-contract/README.md) for the module's contract surface.

### Origin: v1.12 deploy-gate bug

The trigger was the v1.12 deploy-gate failure mode: release lifecycle enforcement existed, but the system still had too many places where "valid status" and "allowed transition" were represented independently. That made it possible for one layer to permit a state change that another layer did not fully understand.

### Transition-gate rollout

The first repair moved lifecycle enforcement into synchronous transition gates, one release at a time:

- `v0.2.0`: release transitions gained deploy-gate enforcement in the local path
- `v1.13.0`: the same gate model expanded the release path in core/local wiring
- `v1.14.0`: the rollout closed, so every release flow used the same gate-driven transition architecture

That work fixed where lifecycle checks ran, but not yet what declared the status set.

### v1.15.0: runtime source of truth

The next step made lifecycle YAML load-bearing at runtime. Process definitions became the authoritative runtime state machine for entities that opt into them: states, transitions, gate bindings, and preconditions all come from YAML rather than scattered hand-maintained logic.

At that point the YAML was the runtime source of truth, but drift was still possible because several compile-time artifacts still listed statuses by hand:

- lifecycle YAML state lists
- Go status constants and helper functions
- OpenAPI enum definitions
- downstream generated clients derived from OpenAPI

Runtime checks could catch some mismatches, but they could not make them impossible.

### v1.16.0: compile-time source of truth

v1.16.0 closes the loop. The lifecycle YAML now drives:

- Go status constants and helper functions through [`tools/gen-lifecycle/main.go`](../tools/gen-lifecycle/main.go)
- OpenAPI enum fragments such as [`api/task_status_enum.yaml`](../api/task_status_enum.yaml)
- downstream generated clients that consume the checked-in OpenAPI, including TS clients in dependent repos

### Cross-repo source of truth

The four canonical SDLC YAMLs were lifted into the `wefthq.dev/weft/sdlc-contract` subdir module. The hand-edited declarations now live in:

- [`sdlc-contract/workflows/software-engineering.yaml`](../sdlc-contract/workflows/software-engineering.yaml)
- [`sdlc-contract/workflows/design-lifecycle.yaml`](../sdlc-contract/workflows/design-lifecycle.yaml)
- [`sdlc-contract/workflows/release-lifecycle.yaml`](../sdlc-contract/workflows/release-lifecycle.yaml)
- [`sdlc-contract/workflows/escalation-lifecycle.yaml`](../sdlc-contract/workflows/escalation-lifecycle.yaml)

The contributor contract is now:

1. Edit the lifecycle YAML.
2. Run `make generate`.
3. Regenerate any clients that consume the updated OpenAPI.
4. Commit the YAML and generated outputs together.

The drift guard is equally simple: regeneration must leave a clean diff. In practice that means `make generate` followed by `git diff --exit-code` in CI and locally before merge.

### Why this matters

After v1.16.0, adding a status is intentionally boring. There is one hand edit, then regeneration propagates that status through the Go model, the OpenAPI schema, and any client code built from the schema. Runtime checks still provide defense in depth, but the main protection is structural: the lifecycle YAML is the only hand-maintained status declaration.

### Bidirectional schema/YAML consistency check

[`core/process/schema_validation.go`](../core/process/schema_validation.go) verifies that the active process state set and the canonical schema state set agree. `VerifyStates` rejects YAML that names states the schema does not know; `ValidateAgainstSchema` adds the reverse direction — schema states missing from the YAML are flagged unless explicitly allowlisted via `SchemaValidationOptions.DeprecatedSchemaStates`. This is defense in depth on top of the codegen contract: the generator stops drift at compile time, and this check stops drift at startup.

### Storage enum enforcement policy

Lifecycle status columns are stored as plain text values: `TEXT` in SQLite, and plain strings in any other provider's store. Weft does not rely on row-level enum enforcement at write time for these lifecycle statuses. Storage trusts the producer path to write status names that came from the active lifecycle YAML and generated artifacts.

This is an accepted risk. Adding database-level enum checks would add migration friction whenever a lifecycle state changes: SQLite `CHECK` changes require table rebuilds, and other storage engines (columnar and document stores) often cannot enforce enum constraints at all. Those per-engine differences would add maintenance cost without a stronger guarantee than the producer-side lifecycle contract already provides.

The runtime safety net is the load-time bidirectional schema/YAML consistency check added in PR `weft#52`. Any plugin that loads lifecycle YAML with a state-name divergence from the generated schema fails startup instead of running with a partially understood lifecycle. That keeps YAML, generated Go helpers, and generated OpenAPI enum fragments aligned before producers can write new lifecycle state.

The remaining risk is external data mutation: a third-party writer, manual SQL edit, or migration leftover could persist an unknown status value directly into storage. Treat that value as `unknown` when reading it; do not silently coerce it to a default lifecycle state. The next plugin startup or lifecycle reload still runs the schema/YAML check, but readers must not hide corrupt persisted data by pretending it is valid state.

If Weft later needs stronger write-time enforcement, for example for multi-tenant isolation or a regulatory requirement, revisit database constraints as generated artifacts. For SQLite, that means generator-emitted `CHECK` clauses and table-rebuild migration support; for other storage engines, it likely means a storage-specific audit or validation path rather than a portable enum constraint.

Declared stage outputs and plugin-owned publication: [Stage artifact hooks](architecture/stage-artifact-hooks.md).

## Transition Gate Runner

Lifecycle YAMLs declare the legal transitions; gates declare the conditions under which a particular transition is allowed. The runner that ties them together is `core/transition.Run` ([`core/transition/runner.go`](../core/transition/runner.go)), a synchronous, domain-free hook every deliberate state-flip path calls.

Release status is deliberate workflow state, not a heuristic derived from task activity. Operators advance the release lifecycle explicitly, or an agent-driven workflow runner advances it only where the active YAML binding allows that path. This keeps the lifecycle YAML as the source of truth for state movement:

- `planned -> in_progress` is a deliberate readiness transition guarded by `plan_review`.
- `in_progress -> deployed` is a deliberate shipment transition guarded by `release_shipped`.
- "Release activity" is a derived query over tasks, logs, and other evidence. It is not stored as release state and does not automatically rewrite release status.

The original "release planned but tasks already moving" symptom is prevented at the implementation handoff. The software-engineering lifecycle allows one read-only cross-entity precondition: when a task moves from `ready_for_implementation` to `claimed`, the task flow may ask its release, "are you `in_progress`?" That coupling is intentionally narrow: it reads release workflow state to decide whether implementation can start; it does not mutate the release.

**Two triggers, one chokepoint:**

| Trigger | Examples | How it reaches the runner |
|---------|----------|---------------------------|
| **Operator-driven** | `releases action=update`, `tasks action=update`, `designs action=update`, `resolve_escalation` | MCP handler resolves the process definition, builds evidence, calls `transition.Run` |
| **Agent-driven** | Multi-stage workflow runner in `core/worker` | Workflow runner evaluates the active workflow's gate bindings directly and aggregates per-gate results with `gate.RunResult.Merge` |

**Domain-free contract.** `transition.Run` accepts `(*process.ProcessDefinition, from, to, evidence, gates)`. It does not know about tasks, releases, or designs. Callers load definitions and provide gates via `map[string]GateFunc`. Misconfigured bindings (gate name in YAML not provided in the gates map) return `transition.ErrGateNotFound` — silent successes are impossible by construction.

See [transition-gate.md](transition-gate.md) for the full runner overview.

### Cwd-aware release_shipped gate

The bundled `weft-local` plugin's `release_shipped` gate requires all non-cancelled
tasks to be complete and one clean, pushed target worktree. Its resolver matches
the release's `repo:` label to the basename of the worktree containing the
operator's cwd.
When `repo:` has no usable value, the resolver uses the trimmed `scope:` value
literally. Run deploy from the checkout that matches the release target.
A single-shot dispatch returns a retained result branch that must be
integrated before verifying that checkout. See the
[deploy gate convention](transition-gate.md#deploy-gate-where-it-runs-and-how-to-trigger-it)
and the [local gate implementation](../plugins/weft-local/internal/gates/release_shipped.go).

## Plugin Equivalence

Each plugin owns a complete vertical slice — lifecycle YAMLs (consumed from `sdlc-contract`), gate functions, generated Go status constants, OpenAPI enum fragments, tools, services, and storage. There is no shared library between plugins by design. Cross-plugin equivalence and domain-extraction are complete: this is the shipped architecture, not aspiration.

Each plugin owns the full vertical slice below. The bundled `weft-local` plugin
provides the reference implementation; any installed plugin supplies its own
equivalents (its own gate functions, generated Go status constants, storage
backend, tool handlers + schemas, and services):

| Artifact | weft-local |
|----------|------------|
| Lifecycle YAML source | `wefthq.dev/weft/sdlc-contract` (imported via `sdlccontract.MustRead`) |
| Gate functions | `plugins/weft-local/internal/gates/` |
| Generated Go consts | `plugins/weft-local/internal/model/*_lifecycle_generated.go` |
| Storage | SQLite (`plugins/weft-local/internal/storage/sqlite/`) |
| Tools (MCP + CLI dispatch) | `plugins/weft-local/handlers_*.go` + schema in `plugins/weft-local/schemas/*.json`; routed via `internal/cli/pluginproxy/` and `internal/mcp/plugin_tool.go` (v8.6 plugin-command migration) |
| Services | `plugins/weft-local/internal/service/` |

Both plugins consume the same domain-free `core/process`, `core/transition`, and `core/gate` packages, plus the canonical lifecycle YAMLs from `sdlc-contract`. Anything shared lives in `core/`, `sdlc-contract/`, or `tools/`; anything domain-specific lives in the plugin. The bundled local SDLC plugin lives in `plugins/weft-local/` and owns the local tools, gates, workflows, and generated lifecycle models.

Why this duplication is the deal: a plugin must be replaceable. When a storage/review plugin is installed AND its `activate_when.mode` predicate matches the active config, it takes over storage, gates, tools, and the matching lifecycle wiring from weft-local. `PluginManager.Reconcile` picks one winner per component by source rank (project-local > user-installed > embedded > bundled, with a deterministic tie-break within equal rank: `auth` prefers a credential-consuming plugin, `review` prefers more declared gate types, and name resolves remaining ties) — there is no multiplexing. The MCP tool catalog hot-reloads on mode flips via `notifications/tools/list_changed`. That swap stays clean only if each plugin carries everything it needs to define its slice.

The default local SDLC plugin (`weft-local`) is shipped **bundled** inside the host binary, but it is a distribution artifact — **not** an in-process privilege. The host materializes the bundled plugin to a cache and drives it as an ordinary **subprocess over the `core/plugin/transport` stdio protocol**, through the same discovery/load path a user-installed plugin uses — the default boot path drives the local plugin over stdio rather than an in-process embedded transport. See [architecture/bundled-plugins.md](architecture/bundled-plugins.md) for the bundled-plugin pipeline and the two precedence mechanisms (discovery name-dedup vs component-ownership rank), and [architecture/daemon-stdio-protocol.md](architecture/daemon-stdio-protocol.md) for the daemon-over-stdio surface.

⚠️ **A related hazard lives one layer up, in *which build is running*.** `make install` now builds and copies the same artifact to two paths, but `make build` alone leaves the installed path untouched, so the MCP server and the CLI can still be executing different builds of weft simultaneously — the former disjoint targets hid a corrected document for 18 days. See [architecture/host-binary-staleness.md](architecture/host-binary-staleness.md) for that two-path hazard, and for the post-merge publication window in [§ Limits and rollout](architecture/host-binary-staleness.md#limits-and-rollout), item 1.
See [architecture/boot-and-store-safety.md](architecture/boot-and-store-safety.md) for which plugins the host actually starts at boot (component-bearing owners only; asset-only plugins such as `weft-platform` and `weft-sdlc` are discovered but never handshaked) and how `weft-local`'s store stays boot-safe against an absent, foreign, or incompatible local database.

See [plugin-equivalence.md](plugin-equivalence.md) for the full rationale, the divergence-registry pattern, and what it costs. See [architecture/domain-extraction-final-state.md](architecture/domain-extraction-final-state.md) for the final domain-extraction state.

## State-Machine API

`*core/process.ProcessDefinition` exposes a small, stable query API over the loaded YAML. Use this — do not re-parse YAML at call sites.

| Method | Purpose |
|--------|---------|
| `(*StateMachine).IsValidState(name)` | Reports whether `name` is a declared state. |
| `(*StateMachine).IsLegalTransition(from, to)` | Reports whether `from → to` is permitted (rejects same-state and unknown-state transitions). |
| `(*StateMachine).States()` | Returns the declared state set in deterministic order. |

`IsLegalTransition` is the canonical name. `IsValidTransition` exists as an alias for backward compatibility. New code should call `IsLegalTransition` directly. See [`core/process/statemachine.go`](../core/process/statemachine.go) for the implementation.

The state machine is constructed via `NewStateMachineFromConfig(StatusConfig)` (entity-agnostic) or `NewStateMachine(*ProcessDefinition)` (which extracts the config). Both produce the same machine — `StatusConfig` is the domain-free shape.

## Gate System

There is one gate-system shape in the codebase: [`core/gate`](../core/gate/) — typed `GateFunc(ctx, StageOutput) (Result, error)`, domain-free. Used by `transition.Run`, the agent-driven workflow runner, and the MCP gate handler (via `internal/process.GateRegistry` which returns `core/gate` results directly).

There is no top-level `internal/gate.Pipeline[T]` shape: plugin-shaped review primitives live entirely in each plugin. Review-pipeline primitives (`Pipeline[T]`, `Gate[T]`, `Finding`, `Score`, `DeriveDisposition`) live in [`plugins/weft-local/internal/review`](../plugins/weft-local/internal/review/) with the public facade at [`plugins/weft-local/review/review.go`](../plugins/weft-local/review/review.go) (imported by consumers as `pluginreview`) — see the gate implementations under [`plugins/weft-local/internal/gates/`](../plugins/weft-local/internal/gates/). Another installed plugin owns its own equivalents.

Don't reintroduce a top-level `internal/gate` package; if a primitive needs to be shared across plugins, lift it to `core/gate` (typed, domain-free) instead. The structural enforcement is `make lint-core-purity`, which covers core orchestration paths and blocks provider-shape vocab like `ProjectData`, `SubmittedFiles`, `HydrationMode`, `project_data`, `submitted_files`, and `file_content`.

Review routing now uses the neutral `internal/plugin/gate_router.go` adapter: core sends an opaque `input` envelope to the active `review` component and decodes a generic `core/result.Result`. Provider-specific request payloads, SSE event semantics, and storage projections belong in the owning plugin.

CLI/MCP dispatch for review-related commands (`weft code review`, `weft releases review`, `weft designs review`) goes through the same generic plugin-proxy mechanism as the rest of the SDLC tool surface: the cobra wrappers in `internal/cli/pluginproxy/` and the MCP plugin-tool catalog in `internal/mcp/plugin_tool.go` resolve the active plugin's tool schema and route to its handler. Neither the host CLI nor the host MCP layer imports the plugin's review primitives — the review-shaped fields (`findings`, `dimensions`, `disposition`) reach the user only inside the plugin's JSON result envelope. See [`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md).

## Process Definitions (YAML Schema)

Weft supports declarative process definitions that control task state machines, gate bindings, and preconditions. A definition is resolved in tiers — a project-local `.weft/process.yaml` (tier 1) wins over `.weft/workflows/default.yaml` (tier 2), which wins over the active plugin's named patterns (tier 3) and the core embedded fallback (tier 4). The tiers are not interchangeable for gate bodies: see [ADR 0004](adr/0004-gate-configuration-contract.md) for what each gate field means at each tier, and [gate-authoring-surfaces.md](architecture/gate-authoring-surfaces.md) for how bindings are validated and run.

### Dispatch and placement

`weft reconcile --kind release --id RID --target deployed` is report-only.
An explicit `--apply` requests typed decisions from the plugin that owns both
daemon and storage. A local owner such as weft-local or an authenticated
cloud-trusted owner can declare actions with runtime reconciliation support.
For example, weft-local selects ready tasks from an in-progress release.
The host preserves the gate report, preflights the batch and dispatches stored
subjects synchronously on the calling host through the same ad hoc Service
below, even when the owner supports remote enqueue. The admission
key covers the observed revision and subject. A signed reserve condition
checks readiness inside the claim transaction. Replays require settled
completion evidence. See [ADR 0029](adr/0029-owner-declared-reconciliation-actions.md)
for exits and failure handling. Suggested commands never authorize dispatch.

Host-only `weft adhoc enroll --root <absolute-source-root>` is the preferred
issuer enrollment path; taskless dispatch retains lazy enrollment through the
same host bootstrap. See [issuer provisioning](architecture/adhoc-issuer-context.md)
for read-only re-enrollment, explicit rotation and provider-scoped export.

[ADR 0019](adr/0019-execution-model-and-placement.md) and
[ADR 0020](adr/0020-run-identity-and-dispatch-placement.md) define one dispatch
operation with `pool` and `adhoc` placement. MCP enqueue forwards either placement
to `internal/daemon/dispatch.Service`. Pool submission remains in the active
plugin queue. The scheduler also submits through this Service: it transfers a
public frontier grant to a durable admission, and a worker executes it. Scheduler
`max_concurrent` counts outstanding journal reservations/runs across restarts,
not local engine slots. Ad hoc execution calls `core/worker.RunOnceExecutor` directly with
the same workflow, prompt extractor, gates, renewal runner and finalizer as the
managed worker, using a per-lease workspace and host authority in daemon.db.
Taskless prompts create no task and require no SDLC plugin. Task-backed ad hoc
runs coordinate plugin policy guards with host fencing before execution.

For a completed task, run
`weft tasks dispatch <task-id> --placement adhoc --fix-base weft/lease/<id> --fix-feedback-file <path>`.
Supply one local UTF-8 file of nonblank feedback up to 64 KiB. The
[active provider](architecture/daemon-stdio-protocol.md#retained-ad-hoc-fixes)
must support an audited reopen. The host checks the named delivery against
task history, local run evidence and the source checkout. Choose a recorded
result for this task (`FIX_BASE_NOT_TASK_RESULT`). If its branch was deleted
(`FIX_BASE_MISSING`) or moved (`FIX_BASE_CHANGED`), inspect the original
delivery before retrying. For a tip already in source HEAD (`FIX_BASE_MERGED`),
use a new task.

A fix starts a fresh implementation session with the approved design and
reviewer feedback. It leaves the prior branch intact. The new lease starts
at the recorded local commit even when absent from every remote. As in
other ad hoc runs, the external-effect guard observes configured remote
refs. Provisioning performs no fetch or push.

Ad hoc run state follows the source. A directory is a weft project when its
`.weft` is a real directory (not a symlink) holding a regular `project-root` or
`config.json` marker, or any other non-empty state — a plugin-only cloud project
with `cloud.yaml`/`daemon.db` counts, as does a stray `.weft` from an older run,
so those runs stay recoverable. The home directory counts only with a marker,
because `~/.weft` is user-global state. When `--root` is a weft project,
daemon.db, enrollment locks and retained run-sessions live in that project's
store; a linked Git worktree resolves to its project's store through the Git
common directory, so run state and the retained lease branch land in the same
repository. When `--root` is
not a weft project, the same state lives under the effective runtime root at
`adhoc-states/<sha256 of the canonical source path>/`, with a source marker
recording the path, leaving the source directory untouched; the retained lease
branch still lands in the source repository. This is an operator ruling and
complements the storage-command refusal outside a project.

A third kind of placement is a **named placement**: `placement:<name>`, declared by a
trusted installed plugin (the ADR 0020 amendment). `weft tasks dispatch --placement NAME
[--image-selection REF]` and MCP `daemon action=enqueue` with `placement` pass the name
to the same Service. Omitted placement still means `pool`, and legacy `target=remote`
still routes to pool. The host resolves the name before maintenance enrollment or any
effect, and refuses with one of three typed host errors:
`PLACEMENT_UNREGISTERED` (no trusted declaration), `PLACEMENT_PROVIDER_DISABLED`
(declared but inactive, ambiguous, untrusted or incompatible), and
`PLACEMENT_TASK_OWNER_MISMATCH`. The last one applies because v1 requires the placement
component and the pinned `daemon` task-lifecycle binding to be one active plugin
installation. The host compares the two bindings in one snapshot under the plugin
manager's lock, by instance, source, physical directory and transport.

Next, the host negotiates the provider's contract and attaches its execution profile.
It then resolves the active workflow (ADR 0009) and the owner's start state (ADR 0015),
and refuses unsupported stage features before hydration or journal effects. A workflow
that needs session affinity, artifact hooks or context transfer, for example, fails
with a diagnostic naming the feature. Finally the host freezes the request in the
admission journal under one run ID and submits it through a router pinned to the
resolved binding, which refuses if that binding changes. A
`PLACEMENT_PROVIDER_REFUSED` reply keeps its provider code and retryability. CLI and MCP
omit provider detail values and provider text.

A fresh named admission also freezes the project root's committed `HEAD` as the source
reference; a non-repository or unborn `HEAD` refuses before any effect. The enqueue goes
through the same submission journal as pool: the exact envelope is stored before the
first send, and a lost reply leaves the attempt `unknown` rather than minting again.
Only after the provider's acceptance is verified and recorded does the host ask the
provider to stage the workspace (`placement_upload_workspace`), bound to the accepted
run, admission key and frozen source. An exact-key replay, including one after a daemon
restart, reads the journal: it skips an accepted enqueue, resends the identical upload
request if staging is still pending, and sends no further enqueue or upload once the
workspace is staged or a verified `PLACEMENT_WORKSPACE_EXPIRED` has been recorded. CLI and MCP report
the run, the key and the workspace state (`pending`, `staged` or `expired`), and
recovery inspection shows the same state without the hydrated request.

Once the workspace is staged, the host makes one bounded `placement_terminal_receipt`
read. A settled receipt is verified against the accepted run, recorded in
`dispatch_placement_terminal_observations` (one row per run, write-once, attributed to the
provider frozen at admission) and only then shown. A complete run reads `Run <id>
completed (reported by <provider>, delivery unverified)` in the CLI, and MCP returns
`terminal.kind` and `terminal.provider_completion`. The host does not verify result
delivery; that is the operator's v1 policy for provider-reported completion. A failed read
leaves completion unobserved, and the next exact-key replay reads again, or returns the
committed observation without calling the provider. The wire contract lives in
`core/plugin/daemonproto/placement_*.go`, the host seam in
`internal/daemon/dispatch/named_placement.go`, and the composition in
`internal/app/daemon_named_placement.go`.

Both placements apply the same
[Codex sandbox and approval contract](architecture/stage-execution-settings.md#codex-sandbox-and-approval).

The remote queue requires an executor or a configured default. When a dispatch
selects the remote enqueuer and the request omits `executor`, preparation uses
`dispatchCfg.DefaultExecutor` as the required engine; with neither, it refuses at
preparation with the typed `EXECUTOR_REQUIRED` (`*executor.ExecutorRequiredError`)
naming the offered executors, after model validation and before any journal,
receipt, task-creation or work-session effect. Provider self-selection across the
offered executors is not supported yet, so an omitted remote engine is never
forwarded as an empty `required_engine`.

The outcome names the retained local result branch, head and base commits; runs
never push.
Foreground dispatch keeps evidence readable after its workspace is cleaned up.
The `result_reference` object (the `result=` line in text output) names the
retained local branch, repository locator, base and head; `weft run inspect
--root <project> --run-id <id>` reads the run's retained terminal record from
`daemon.db`, returning the run ID, attempt, `terminal_confirmed`, the terminal
kind and reason, the engine-exit diagnostic and any snapshot `result_reference`
(including after supported branch removal). With `--output-format json`, the
completed run also reports the gate roster that ran (`gates`, one `name` with the
recorded `verdict` per gate when the runner evaluated it individually, plus
`gate_roster_source`) and the finalizer terminal report (`provider_terminal`,
`report_kind`). A waived unavailable `code_review` gate with no verdict is
disclosed as `code_review_status=not_performed` (with `completed without code
review` on a completed text outcome and the same field from `run inspect`); a
run with a code-review verdict omits the notice. For a stored task, the durable per-gate audit stays readable
through `weft tasks list_gate_evaluations --task-id <id>`; a taskless prompt run
creates no task, so its roster is only the run's own reported observation.
`weft tasks dispatch <task-id> --placement adhoc --executor pi [--model <model>]`
composes this same service inside the CLI process; it does not call a running
daemon or construct another execution path. Its compatibility leaf also accepts
`--prompt <text>` without task creation or an SDLC plugin. `--root` selects source
context before App boot, while managed provisioning selects the engine cwd.
The host observer wraps the run-once sink without changing receipts, streaming
acknowledged states and gate evaluations without polling storage. Final mode,
actual gate roster, local result reference and one typed `outcome=` observation
follow cleanup. SIGINT reaches the same engine cancellation and process join.
The root exit transport admits 130 only for its typed interrupted carrier;
other commands retain the existing 1..125 coercion. Dispatch leaves code 4
unassigned. See the served executor-adapters topic for the complete exit table.
Per-stage engines, session continuity across stages, stage ranges
(`--stage-range`) and how pool placement negotiates them with its provider:
[stage-execution-settings.md](architecture/stage-execution-settings.md).

On macOS, after ad hoc cleanup and outcome selection, the host takes one
process snapshot if an engine started. It lists live processes with parent
PID 1, the dispatcher's effective user and resource coalition, and a start
time after the first engine launch. Each match appears before the outcome.

```text
WARNING pid=412 started_at=2026-12-20T20:00:00.123456Z executable="sleep" This process started during the run and may belong to it or another agent. Check with /bin/ps -p 412 -o pid,ppid,lstart,comm
```

JSON includes an optional `detached_process_warning` object with a `message`
and, for matches, a `processes` array of `pid`, `started_at`, `executable` and
`check_command` fields. A clean check omits the warning. A failed snapshot
reports “Detached process check could not run.” Partial results say
“Detached process check incomplete.”

Run the printed command and compare the executable and start time (allow for
local time and whole seconds in `ps`). A PID may have exited or been reused.
Other agents in the same login session may share the coalition, so their
processes may appear. Launchd-started processes in separate coalitions,
including work requested through `open`, `launchctl` or XPC, are not listed.
The check sends no signals and leaves the outcome, exit code and lease unchanged.

Managed pool and ad hoc turns share `configured_git_refs_v1` observations: before
and after every engine call, the runner reads configured external Git refs and
refuses changes associated with the observed run footprint before dependent gates
or completion. Completely evaluated, disjoint ref changes are ignored. Missing
local object graphs on hosted remotes require fail-closed recovery, not pass-through;
a busy shared hosted repository can therefore still interrupt a local-only run.
The host uses system or global Git credential helpers for private HTTPS reads.
Configure a noninteractive or pre-authenticated helper for headless runs.
`remote_baseline_authentication_failed` names the remote and explains how to
configure access. Other unreadable remote advertisements report
`remote_baseline_unreadable`. When classified, the cause appears in the evidence
as `ErrorClass`, in escalation metadata as `external_effect_error_class`, and in
the diagnostic and ad hoc CLI output as `error_class=` with one of `deadline`,
`invalid_advertisement`, `authentication`, `network`, `redirect_refused`,
`redirect_policy_unavailable`, or `output_limit`. The observer leaves missing
objects unfetched. This detects changes; it cannot prevent arbitrary subprocess
effects or observe metadata-only external APIs. Uncertain started turns hold
their local branch/worktree for manual inspection.
See [the runner contract](architecture/runner-contract.md#configured-external-reference-observations)
and [external-effect outcomes](architecture/executor-run-outcomes.md#external-effect-outcomes).

The [Result landing](architecture/result-landing.md) design describes how an
operator or coordinator integrates a retained result after delivery.

### Which definition a dispatch actually runs

`weft tasks dispatch` and the daemon's `redispatch` resolve the ACTIVE
definition through the same file-tier walk `weft workflow show` prints
(`core/process.LoadProjectWorkflowFile`, read at call time so a long-lived
daemon sees edits), and the lease carries the file bytes verbatim. With a
tier-1 or tier-2 file present, only that file's `process.name` (or no
`--workflow` flag) is selectable: any other name, including `default` or a
plugin pattern, is a reported collision rather than a silent shadow, and an
invalid file refuses dispatch instead of enqueueing without gates. Only when
no file exists do the plugin's named patterns resolve. A project created by
`weft init` carries a tier-2 `.weft/workflows/default.yaml`, so a no-flag
dispatch there attaches the software-engineering workflow. Fresh stored-task
dispatch in either placement requires a resolved workflow before prerequisite
policy, including when force is supplied. Taskless ad hoc prompts retain the
option to skip automatic workflow selection.
Decision and rejected alternatives: [ADR 0009](adr/0009-active-project-workflow-dispatch.md).

### Authoring a tier-1 `.weft/process.yaml`

Validate it with `weft workflow show`. Since release AE that command refuses exactly what the runtime loader refuses, in two passes after parsing:

1. **A tier-1 file may not carry any non-empty gate body.** `gates:` declares names only (`verification: {}`); a body with `deterministic`, `dimensions`, `threshold`, `stochastic` or the retired script keys is rejected with a message naming the keys. Plugin-owned implementations are *selected* by name — a body does not create one (ADR 0003).
2. **Every bound gate name must resolve against the active plugins' static declarations** (`bundle.gates` ∪ the selected review provider's `handles_gate_types`). An unresolvable name is a hard error naming the gate, each declaring plugin, and the available names. To bind a gate a not-yet-installed plugin will provide, say so on the binding with `allow_unresolved: "<reason>"`; it tolerates absence (warns) rather than skipping the check, so the same file stays silent once the provider is installed.

The shape that validates, and the gates the bundled plugin declares, are **generated into the served docs from the runtime catalog** — read `weft docs get --topic platform-overview` (the `runtime-gates-overview` region) and `weft docs get --topic gate-authoring` rather than a copy here. The binding-level keys an author can set are:

<!-- weft:generated id=gate-policy-example -->
```yaml
gate_bindings:
  - transition: {from: running, to: completed}
    gate: verification            # must resolve statically, or carry allow_unresolved
    auto: true                    # refuse the direct transition; the runner must evaluate the gate
    on_unavailable: escalate      # default; escalate | fail | pass | allow_if_unresolved
  - transition: {from: running, to: completed}
    gate: llm_review
    allow_unresolved: "served by a review provider this project has not installed yet"
    auto: true

gates:
  verification: {}                # names only at tier 1
  llm_review: {}
```
<!-- /weft:generated id=gate-policy-example -->

Worker policy `allow_if_unresolved` permits a policy pass only when neither active
owner declares the gate (`unresolved`); declared evaluator failures (`unavailable`)
escalate. The pass, fail and escalate policies apply regardless of the reason.
The second binding uses the default shown in the first. The audit records the
outcome as unavailable along with the class and effective action.

To exercise a gate before binding it — with no task and no SDLC store — use `weft gate run <name> --evidence '<json>'`; its `--help` lists each declared gate's evidence contract, and its exit codes distinguish pass, findings, unknown gate, malformed evidence and an unavailable provider.

### Getting Started: Enabling Design Enforcement

**Option 1: Use a bundled pattern** (recommended)

```bash
# Set the process in config — activates the full design-gated workflow
weft config set process software-engineering
```

This loads the plugin's `software-engineering` pattern (from `sdlc-contract/workflows/software-engineering.yaml`), which includes `needs_design` states, design and code review gate bindings, the `approved_design_if_required` precondition and escalation. Tasks created with `needs_design=true` are blocked from claiming until the design is approved. The pattern names a plugin provides, and which file each maps to, are declared in that plugin's manifest (`plugins/weft-local/plugin.yaml`, `workflows:`) — read it rather than a table here; note that the bundled plugin maps `default` to the same file as `software-engineering`, and that `plugins/weft-local/workflows/default.yaml` is packaged but selected by nothing.

**Option 2: Write a custom `.weft/process.yaml`**

Create `.weft/process.yaml` in your project root following the authoring rules above. Include the `needs_design`, `design_ready`, and `ready_for_implementation` states plus the `design_review` gate binding to enforce the design workflow; under the bundled plugin alone `design_review` is served by no declared provider, so that binding needs `allow_unresolved` (the stock pattern carries a reasoned one for exactly this case). Once the file exists, `weft tasks dispatch` selects it with no `--workflow` flag (or with `--workflow` naming its `process.name`), and any other name is refused as a collision; see [Which definition a dispatch actually runs](#which-definition-a-dispatch-actually-runs) and [ADR 0009](adr/0009-active-project-workflow-dispatch.md).

## Configuration

Daemon configuration is a separate surface: `weft init` persists executor
selections while the host resolves defaults at load time. See
[daemon configuration](architecture/daemon-config.md) for list replacement,
notification omission, legacy model warnings and compatibility.

`internal/config/config.go` manages `.weft/config.json`:
- Flat key-value JSON with dotted keys
- `Config` struct with `json:"dotted.key"` tags
- CLI: `weft config list|get|set|unset`

### Two tiers, merged per key

Config exists at two tiers: **project** (`<repo>/.weft/config.json`) and **user**
(`~/.weft/config.json`). `config.Resolve` merges them **per key** — a key set only
at the user tier is honoured inside a project, and a project value overrides the
user value for that key alone.

The merge operates on **raw maps**, not the decoded struct, because *presence* is
the override signal: an explicit `false`, `""`, `[]` or `{}` must beat an
inherited value, and the typed struct cannot distinguish "set to false" from
"omitted". `ResolvedConfig.KeySources` reports which tier each key came from.

- `config get` / `config list` report the **effective** (resolved) value, so what
  you see is what consumers obey.
- `config set` writes the **project** tier by default; `--user` targets the user
  tier. Writes are key-scoped (`config.WriteKey`), preserving every key they do
  not touch.
- Under presence semantics absence means "inherit", so removal has its own verb:
  `weft config unset <key>` removes the key from the selected tier (project by
  default, `--user` for the user tier) and resolution falls back to the other
  tier or the built-in default.

Generic keys (`config.Keys()`):

| key | type | default | effect |
|---|---|---|---|
| `export.enabled` | bool | `false` | write JSON sidecar files on mutations |
| `install.auto_sync_disabled` | bool | `false` | skip client-asset sync on plugin install/remove |
| `plugins` | map | `{}` | per-plugin component enable/disable |
| `plugins_disabled` | list | `[]` | plugin names to skip at startup |
| `process` | string | `""` | bundled process name, or empty for default |
| `review_roots` | list | `[]` | additional directories allowed as code-review roots by `weft-local` |

### Plugin-contributed config keys

Beyond the fixed host `config.Keys()` (above), a plugin may **declare additional
operator-settable config keys** in its manifest. This is a generic, domain-neutral
mechanism: it lets a plugin expose a tiered, forwarded config value without core
ever naming a specific key (which `lint-core-purity` forbids in `internal/config`).

- **Declaration.** A plugin lists keys under a top-level `config_keys:` manifest
  block (`internal/plugin.ConfigKeyDecl`: `name`, `type` ∈
  {`bool`,`string`,`string_list`}, `description`). A declared name must be a dotted
  lower-snake identifier (e.g. `acme.enabled`) and must not collide with a reserved
  host key. Validated in both the YAML and JSON manifest parsers and the manifest
  JSON schema.
- **Acceptance + type-check.** `config set`/`get`/`list`/`unset` (CLI and MCP)
  discover the active plugins, build a `config.KeySet` (host keys ∪ declared plugin
  keys via `plugin.ConfigKeySpecs`), and accept a declared key while still rejecting
  a truly-unknown key. A value that does not match the declared type is rejected.
- **Tier merge.** Declared keys merge **per-key exactly like generic host keys** —
  presence-based, project overrides user (`config.mergeRawByKey`). They never enter
  the typed `config.Config`; they ride in the raw-map layer and surface on
  `ResolvedConfig.PluginValues` as raw JSON, so core neither names nor types them.
- **Forwarding.** `internal/authconfig.BuildPluginConfigSnapshot` forwards each
  declared key's resolved value into the plugin `ConfigSnapshot` (bool/string →
  strings, string_list → string-slices). **An unset key is NOT forwarded** — the
  plugin then applies its own default. The host never fabricates a value.
- **`auth.*` keys** remain a separate four-way merge in `internal/authconfig`
  (manifest → user → project → env, env wins); `plugins` is still taken whole from
  the winning tier.

weft-local declares `list.max_page_bytes`. Set the decimal byte value with
`weft config set list.max_page_bytes 4194304`. The provider resolves the
setting when it starts, using 8 MiB by default. It accepts 1 KiB through
15 MiB and warns and uses the default for an invalid value. The budget
counts the encoded provider page, including guidance, filter echoes and
CLI-control metadata. A row or required metadata that cannot fit produces
`FRAME_TOO_LARGE` with the request offset, budget and cause. Restart a
running daemon to pick up a configuration change.

**Design enforcement is deliberately NOT a config key.** The `needs_design` claim
gate stays ON by default and is controlled by process definitions, not a config
toggle (see [Disabling Enforcement](#disabling-enforcement)); exposing it as an
operator-settable key would turn a fail-safe into an operator-disable. The
mechanism above is generic and available to any plugin, but a plugin should not use
it to gate a safety mechanism. See
[`docs/plugins/environment-and-transport.md`](plugins/environment-and-transport.md).

## JSON Export

When `export.enabled` is true, mutations write/delete JSON files under `.weft/<entity>/<id>.json`. Best-effort -- failures logged to stderr but don't block the mutation. `txStore` buffers export operations until commit for atomicity.

## MCP Server

`internal/mcp/server.go` -- stdio transport via `mcp-go` library. All logging goes to stderr. Stdout is exclusively JSON-RPC.

## ID Generation

`plugins/weft-local/internal/model/id.go` -- `GenerateID()` returns a random
16-character hex string (8 random bytes, hex-encoded). Owned by the plugin,
not the host.

## Error Handling

Six sentinel errors in `plugins/weft-local/internal/model/errors.go`:
- `ErrNotFound` -- entity doesn't exist
- `ErrConflict` -- unique constraint or OCC violation
- `ErrInvalid` -- validation failure
- `ErrUnauthorized` -- authentication required or insufficient
- `ErrForbidden` -- caller lacks permission for this operation
- `ErrQueued` -- write queued for offline replay (remote store unreachable)

Each adapter maps these to its output format:
- Plugin tool handler: `mapError()` (in `plugins/weft-local/plugin.go`)
  produces an OODA error envelope (`INVALID_PARAMS`, `NOT_FOUND`, …). The MCP
  server and the CLI plugin proxy both forward that envelope verbatim — MCP
  to the JSON-RPC client, CLI to stderr per
  [`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md) §6.
- Host CLI (`internal/cli/`) is domain-free; the only error mapping it does is
  on generic host commands (config, auth, daemon).

## Verification Gates

Reviews in weft form a multi-stage verification pipeline. Each gate constrains downstream gates:

```
Plan review (releases action=review) → Design review (designs action=review) → Code review (code action=review)
```

**weft-local:** Deterministic structural checks cover section presence, alternatives, implementation phases and security heuristics; they judge no content and never approve or transition a task. Independent `designs attest` approval is required after a current passing receipt. Migration 58 preserves only qualifying in-flight historical revisions as a labelled legacy pass. See [local design attestation](architecture/local-design-attestation.md) for authority, revision binding and the audited operator override.

weft-local plan and code review tools also report structural scope, rule
invocations, completion, and limitations. Their public responses omit the
policy score. `APPROVED` means the available checks met the local policy.
Starting a release runs the plan gate against current data. The deploy gate
uses the stored commit-bound evidence from a release-scoped code review.

**Other review providers:** an installed plugin that owns the `review` component can add stochastic evaluation behind the same gate interface.

**Gate infrastructure:**
- `plugins/weft-local/internal/review/pipeline.go` -- `Pipeline[T]` runner, `Gate[T]` interface, `Result` type
- `plugins/weft-local/internal/review/score.go` -- `Score()` (weighted per-dimension penalties), `DeriveDisposition()` (threshold-based; defaults are `DefaultThreshold` in `plugins/weft-local/internal/gates/design/dimensions.go` and `plugins/weft-local/gates/code/code.go`)
- `plugins/weft-local/gates/design/` -- Design dimensions, structural gate, threshold config
- `plugins/weft-local/gates/plan/` -- Plan dimensions, release structure gate
- `plugins/weft-local/gates/code/` -- `StaticGate` (todo/fixme markers, hardcoded secrets, companion-test presence, function length)
- Release-scoped code review stores commit-bound evidence in `review_results` for the deploy gate. [Code review invocation](architecture/code-review-invocation.md)

**Code review with another review provider.** The selected provider owns its
review client and any file callbacks it supports. The
[tool callback protocol](../specs/bridge/tool-callbacks.md) describes how a
provider can scope callbacks to allowed roots.

**Pattern hints:** Review handlers inject `pattern_hint` into JSON responses to guide the agent to the next pipeline step. See [research/workflow-guidance-pattern.md](research/workflow-guidance-pattern.md) for details.
