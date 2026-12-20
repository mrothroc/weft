# Boot Activation & Store-Safety Contract

Plugin activation and storage readiness meet at the same moment: host startup. Both
contracts keep a backend that is inactive, broken, or incompatible from crashing or
spamming every command.

## Source of truth

- `internal/app/app_plugins.go` — `bootStdioPlugins` and `componentsOwnedBy`
- `internal/plugin/manager_reconcile.go` — `PluginManager.Reconcile`
- `internal/plugin/precedence.go` and `internal/plugin/manifest.go` — source rank and
  manifest component helpers
- `internal/app/app_bundles.go`, `plugins/weft-platform/plugin.yaml`, and
  `plugins/weft-sdlc/plugin.yaml` — asset discovery and asset-only manifests
- `plugins/weft-local/plugin.yaml` and `internal/app/plugin_supersession_test.go` —
  local component declarations and retained-set guards
- `plugins/weft-local/internal/storeinit/` — the single read-write opener
  (`OpenSQLite`) and the single lazy handle (`LazyHandle`); `plugins/weft-local/lazy_store.go`
  and `plugins/weft-local/embeddedstorage/storage_sqlite.go` delegate to it
- `plugins/weft-local/internal/storage/sqlite/schema_migrations.go` and
  `plugins/weft-local/internal/storage/sqlite/schema.go` — lineage verification and
  incompatible-database errors
- `internal/app/app.go` and `internal/plugin/entity_request.go` — provider and storage
  readiness checks

## Plugin Boot Activation Contract

`bootStdioPlugins` first runs `PluginManager.Reconcile` and takes an ownership
snapshot. It then skips discovered plugins in this order:

1. The manifest transport is not `stdio`.
2. The plugin is already in `StateFailed`.
3. The plugin owns zero components in the post-reconciliation ownership snapshot.

Survivors are passed to `PluginManager.Activate`; a heartbeat dispatcher is then
attached to each successfully activated plugin.

The third predicate is **owned after `Reconcile`, not declared in the manifest**.
`Manifest.EnabledComponents()` exists, but `bootStdioPlugins` does not use it as the
boot predicate. This distinction is load-bearing: a plugin may declare runtime
components yet lose all of them to higher-precedence providers.

`PluginManager.Reconcile` derives the component set dynamically from manifest
declarations. For each component, the highest-ranked enabled declarer wins:
project-local (4) > user/installed (3) > embedded (2) > bundled (1) > unknown (0).
Deployment mode does not gate eligibility.

For enabled declarations, the retained-set rule is:

```text
retained(plugin) = components declared by plugin
                 − components won by higher-precedence declarers

boot(plugin) iff retained(plugin) is non-empty
```

`weft-local` currently declares `{storage, gates, patterns, daemon}`. The
currently-shipping higher-precedence installed SDLC plugin declares `storage`,
`patterns`, and `daemon` among other components, but not `gates`; therefore
`weft-local` retains exactly `{gates}` and boots. The live observation is:

```text
INFO msg="stdio plugin booted successfully" plugin=weft-local components=[gates]
```

**Dated external-fact caveat:** that installed manifest lives outside this
repository. Its component set was verified on 2026-07-26; re-verify it rather than
assuming the set remains unchanged. If the installed plugin ever declares `gates`,
`weft-local` retains nothing, is never booted, and its store is likewise never
opened. The store-safety invariant holds in either case.

`internal/app/plugin_supersession_test.go` guards this boundary with
`TestBootStdioPlugins_RetainedComponentSet` and
`TestWeftLocalDeclaredComponents_Pinned`.

The ownership form subsumes two zero-component cases:

- An **asset-only plugin** declares no runtime components and therefore owns none.
- A **superseded plugin** declares runtime components but loses every one to
  higher-precedence declarers.

The superseded case prevents a non-owner from opening or migrating a foreign local
store during its handshake.

### Asset-only plugins

`weft-platform` and `weft-sdlc` declare `transport: stdio` and use `binary: weft` as
a placeholder pointing at the host binary, but neither manifest has a `components:`
block. They are the two plugins observed being skipped at boot. Their assets still
load through the independent `loadPluginBundles` discovery path. That path reads
bundle assets from the on-disk manifest through the discovery record and does not
require the plugin process to be running, so skipping runtime activation is lossless.

The converse does not hold, and it is the trap worth naming: a `bundle.tools[]`
entry is served over the transport, so it needs a booted provider.
`SelectActiveBundleTools` therefore refuses to advertise a stdio bundle tool whose
declaring plugin is not `StateActive` — routing to a never-handshaked transport
makes the plugin exit with `expected init frame, got request` and surfaces as
`PLUGIN_CRASHED`. An asset-only plugin must therefore ship assets only; declaring a
bundle tool without a runtime component produces a tool that can never be served.
Both `weft-platform` and `weft-sdlc` declare `bundle.skills[]` and no
`bundle.tools[]`.

> **Rule for contributors:** never reintroduce a fallback that activates a
> zero-component stdio plugin. Asset-only plugins are a first-class supported shape.
> An earlier `["tools"]` sentinel fallback spawned the `weft` host as a plugin
> subprocess. Its normal CLI stdout starts with `w`, not a handshake JSON frame, so
> every command emitted `parsing init response: invalid character 'w'` followed by
> `stdio plugin failed to start at boot`. This is the concrete failure mode of
> transport invariant #5, **Stdout is protocol-only**.

## weft-local store lifecycle: one opener, one lazy handle

The weft-local plugin's storage proxy and embedded storage wrapper share
`plugins/weft-local/internal/storeinit.OpenSQLite` and `LazyHandle`. The public
`sqlitestore` facade retains its direct SQLite constructor. Both routes use
`GuardSelectedStoreOpen` before opening the selected file.

`OpenSQLite` is the plugin's migration-aware opener. It opens and initializes the schema
(`sqlite.New`), then runs the plugin's cohabitation migrations on **every** open.
A migration failure closes the unpublished pool and returns the error, with a true
nil store, so the failure is seen before the store is exposed or advertised as
ready. The read-only opener deliberately bypasses this path and runs no migrations.

The weft-local opener checks the owner fence and the source schema before
initialization. If the pending versioned steps can drop or rebuild tables, it
reserves the SQLite writer, rechecks owner and schema on that reservation, and
publishes a WAL-aware sibling backup before doing any upgrade writes. It then
runs the versioned upgrade and continues WAL and cohabitation initialization.
The same reservation protects the observed source version through the migration
commit. A backup error leaves the live schema, rows, and journal mode intact and
can be retried. Fresh or current stores and upgrades that preserve tables skip
the backup. The current-version lifecycle repair retains its existing path.
Explicit read-only openers refuse a noncurrent stamp without creating a backup.
See [upgrade and restore procedures](../migrate-and-escape.md#upgrading-a-weft-local-sqlite-store).

**`LazyHandle` is the only lazy handle.** It defers the open until the first
operation requiring persisted storage and serializes it under a mutex, not a `sync.Once`: `Once` records the
ATTEMPT, not the outcome, so one transient first failure would be served to every
later caller. Its rules:

- **A successful store is held** until `Close`.
- **Only an incompatible-schema error latches** —
  `*sqlite.IncompatibleDatabaseError` or `*sqlite.SchemaVersionMismatchError`, which
  re-opening cannot cure (`isFatalOpenError`). Anything else (`SQLITE_BUSY`
  "database is locked", an I/O or permission error, an ordinary migration failure)
  latches nothing, and the next storage call re-attempts the open.
- **`Close` is terminal and is checked first.** A handle closed before it ever
  opened never opens, so a later first use neither creates the database nor
  registers storage. Access after `Close` returns `storeinit.ErrClosed`, never a
  closed pool.
- **The success callback runs once, before the store is published**, so a
  concurrent caller never sees a store whose registration has not finished.

**Why one owner.** There used to be two lazy handles and two read-write openers.
The embedded one latched every failure for the process lifetime, so a momentary
lock made the store dead until restart; after `Close` it handed out a closed
`*sql.DB`, and a close before first use did not stop a later open from creating the
database. Consolidating on one opener also means migrations cannot be skipped by
whichever path happened to open first. The embedded daemon and storage initializers
(`InitEmbeddedDaemon`, `InitEmbeddedStorage` and their registries) were deleted
rather than routed through `storeinit`: they had had no host caller since every
plugin moved to stdio, and the daemon one opened SQLite outside the migrations.

The full interface is deliberate. Service constructors type-assert against optional
storage sub-interfaces such as `storage.TaskLifecycleStore`, so a partial proxy would
silently disable capabilities.

Behavior follows storage ownership, not deployment mode:

- **Storage is owned elsewhere.** No storage call routes to `weft-local`, so
  `.weft/sdlc.db` is never opened. This remains true whether `weft-local` boots for
  another retained component or retains nothing and is not booted.
- **`weft-local` owns storage.** Initialized canonical absent reads return an
  empty view, and other absent reads refuse with an actionable path message.
  Existing-file access uses SQLite's existing-file mode with normal migrations.

### Startup outside a project

The host uses the captured working directory to select a project before
evaluating a store default. Outside a project, MCP and account tools can boot
from the static plugin inventory without activating local-store consumers or
extracting the bundled executable. Project-dependent routes return
`NO_PROJECT_STORE` before storage evaluation. Existing explicit-root operations
keep their own root and admission checks.

### Canonical absence and request-scoped empty reads

This refines the **operator decision of 2026-10-09**, “A read of a missing store
at the project's own canonical store path returns an honest empty result with
next-step guidance; every other missing path still refuses, with an actionable
message,” with the **coordinator amendments of 2026-10-10**: retain existing-empty
scope parity and the pre-boot init suggestion, and keep persistent MCP boot stat-only. Read admission remains separate from the authority to create on a write.

`internal/storepaths/read_policy.go:EvaluateRead` owns the canonical decision: the normalized
selected path equals the root's default path from `internal/storepaths`, and
`.weft/config.json` is a regular file. The root is supplied by existing CLI/MCP
resolution, not inferred from the selected file. Explicit canonical `--db`,
`WEFT_DB`, and installed MCP paths are equivalent to the default. The host learns
no entity or guidance rule, and no new storage protocol method is introduced.

The host injects the decided empty/refusal policy before plugin activation using
the [Selected Store Read Policy](../plugins/environment-and-transport.md#selected-store-read-policy).
Persistent MCP readiness is stat-only for both existing and missing selections;
a typo or uninitialized project does not degrade the entire server. Auth, docs,
config and writes remain available. Storage reads of a missing alternate selection refuse with both paths.
Uninitialized canonical reads carry the init remedy. A deliberate entity write
through the ordinary CLI or MCP can create an explicitly selected alternate file.

Scheduler and worker loaders import the same helper before activation, inspecting
the selected daemon owner's local-store declaration and the supplied root. Missing
selections no longer fail loading: the child applies empty/refuse/open at storage
read time. Permission and genuine plugin failures are not empty results. Persistent
boot does not open existing databases either; corruption/incompatibility remains
visible on first storage use. Single-verb CLI existing-file readiness retains its
normal probe. Only typed expected CLI path refusals suppress startup inventory.

Auth, workspace reads and one-shot daemon reads preflight the
declared local consumer and apply the selected policy before activation.
Raw stdio launches, direct plugin construction and embedded lazy reads use the
same policy owner on first access. Direct writable constructors admit canonical
creation before invoking SQLite. Worker inventory, liveness and cost summaries
use a read view before acquiring an SQL-backed daemon capability.
`TestReadPolicyCallSitesAndCopiedDiscriminator` pins these call edges and uses
temporary-fixture negative controls for omitted calls and copied discriminators.

`LazyHandle.ResolveRead` asks `storepaths.EvaluateRead` about the selected path
on first read access. Canonical absence returns an explicit adapter
implementing the normal store and optional workspace, outbox, and queue read
interfaces. It runs no opener, schema migration, or success callback and never
publishes absence into the process's successful-store cache. Entity getters retain
not-found semantics; lists/searches/predicates retain real empty-store parity,
including validation and special latest-review/context contracts. Other absence returns a message-only refusal without invoking the opener or
latching a failure. The lazy proxy preserves it as a protocol tool error. Mutations use guarded write resolution with `Resolve` and `OpenSQLite`. A
dispatcher write context keeps preparatory reads on that same path.

A private request snapshot captures the view only at first read access, after
normal parameter/scope validation. It keeps one request consistent while the next
request re-observes absence, allowing a long-lived MCP server to see another
process's later write without restarting. Terminal closure and fatal latches win
over snapshots. Existing-store scope rules are unchanged: only projects list is
bare-scope empty; the other entity lists need scope or return the same
`WORKSPACE_SCOPE_REQUIRED` as an existing-empty store. Empty project guidance is
plugin-owned and identical for missing and existing-empty catalogs.

## Legacy project store admission

When weft-local is selected for the canonical project store, its owner checks
for populated historical data under the legacy basename before its writable
opener or absent-read adapter can serve the canonical store. A single-verb CLI
read that would short-circuit on canonical absence calls the same inspection
over the storage transport. Persistent MCP keeps first-use admission. Explicit
noncanonical selections keep their existing behavior.

The typed refusal names both paths and the `weft quest-migrate --project-store
--dry-run` command. Apply reads the reserved source through the shared native
migration backup and publishes only after any quest extraction finishes. The
[cutover and partial archival recovery procedure](../migrate-and-escape.md#cutting-over-the-legacy-project-store)
covers offline use and occupied target preservation.

## Foreign / Incompatible Database Detection

Lineage is checked independently of the schema-version integer. An older or foreign
weft can stamp `_weft_meta.schema_version` with a value that collides with the
current version while retaining an incompatible `task_status_log` shape — for
example, `old_status` / `new_status` instead of `from_status` / `to_status`.
Trusting only the integer would let the lifecycle repair audit attempt an
`INSERT ... from_status ...` and surface a raw SQLite error.

`verifyWeftLocalLineage` positively checks `task_status_log` for:

```text
{id, task_id, from_status, to_status, changed_by, changed_at, reason}
```

The check is a no-op when `task_status_log` is absent. When the table exists and
required columns are missing, the detail begins with
`task_status_log is missing columns <list>`. If `old_status` or `new_status` is
present, it appends
` and carries old_status/new_status (old-monolith shape)`.

`verifySchemaVersion` calls the lineage check before comparing the version and
before any mutating lifecycle repair. `IncompatibleDatabaseError.Error()` uses this
base message:

```text
incompatible local database %q: it was created by an older or incompatible weft; move it aside (e.g. rename it) or export it with the old weft and reimport
```

When `Detail` is non-empty, the error appends it in square brackets.

## Stdio-Gated Storage Readiness Probe

`ensureStorageProvider` remains the separate guard for the absence of any active
storage provider:

```text
no storage backend available: no active plugin provides the storage component (install and enable a storage-providing plugin)
```

`NewWithContext` prepares storage readiness when `requireStorageReady` is true.
The interactive `quest` CLI uses the host-owned sibling `.weft/quest.db` and
bypasses provider-storage readiness. Persistent MCP boot keeps readiness
stat-only. An absent initialized canonical store follows the empty-read
contract above.

Boot for a write command is stat-only when the selected store is absent. The
first write calls `storeinit.OpenSQLite`, which initializes the schema and runs
the cohabitation migrations before exposing the store. If initialization fails,
the opener returns a nil store and the error. Boot still pings an existing store
for a write command, so an existing broken store fails closed before dispatch.

When invoked, the probe sends `StorageMethodPing` with an empty
`StorageReadinessRequest`. The method's contract "names NO plugin-owned entity: core
startup owns no domain vocabulary"; it is not a `list` request for any plugin-owned
entity. Earlier docs twice described it as listing projects; that was wrong, and
there is deliberately no entity-named call to fall back to.

This storage-component ping is distinct from the heartbeat's transport-liveness
ping on `component="plugin"`. The heartbeat proves that the process responds; the
storage readiness request forces the possibly lazy store to open.

The readiness call is bounded to 15 seconds and gated to stdio storage providers.
A non-stdio provider is not probed because remote reachability is transient and a
connection blip at boot must not fail-close the runtime.

The provider receives that bound as the request's wire deadline. The host waits a
short grace (`storageReadinessProbeGrace`) past it before giving up. A provider
whose store open runs out of time answers with its own cause at the deadline;
without the grace the host's context expired at the same instant and the cause
was lost to a bare `context deadline exceeded`. When no answer arrives within the
grace, the error says the ping was unanswered and for how long, and gives the
provider's process id and whether that process was still alive:

```text
no storage backend available: storage readiness ping to plugin "<name>" was unanswered after <elapsed> (pid <pid>, process alive): context deadline exceeded
```

Readiness support is optional. `storageReadinessUnsupported` treats canonical
`NOT_FOUND` and the non-canonical `UNSUPPORTED_METHOD` as "readiness not declared,"
not "store broken"; the probe degrades gracefully and boot proceeds. Any real
readiness failure fails closed as:

```text
no storage backend available: <provider error>
```

The `%w` wrapping preserves the provider's actionable underlying detail.

## Boot failure causes and teardown

When `ensureStorageProvider` refuses boot, `NewWithContext` wraps each `StateFailed`
stdio plugin's recorded cause in `*app.PluginStartupError`
(`internal/app/app_plugin_startup_error.go`), whose `Unwrap` reaches the
`internal/plugin` sentinels, so a caller can tell a handshake deadline from an
activation failure. With no recorded failure the generic no-provider text is
unchanged. A plugin that fails during an otherwise successful boot is still only
logged. A selected review owner that declares no gate types is a separate typed
refusal (`*plugin.ReviewOwnerDeclaresNoGateTypesError`, ADR 0008) that does not mark
the plugin failed.

Teardown after a post-activation failure is already handled: `NewWithContext`
defers releasing the plugin manager until it sets `bootSucceeded = true`, so an
early `return nil, err` after activation (for example the readiness probe refusing
an incompatible store) tears down on its own. Do not add an explicit `Close()` at
such a return: it would double-close the manager and skip heartbeat cleanup.

## Persistent core hosts without plugin storage

A storage-less persistent MCP host still serves core tools and taskless ad hoc
dispatch. Run admission, lease authority and receipts live in `daemon.db`; no
plugin task store is opened. Selected owners retain existing readiness checks.

Core worker/dispatch capability does not require the SDLC plugin (KB `d02a9ca3`).
A persistent host may start without storage only when no enabled plugin declares
that component and no storage owner is selected. An inactive selected owner or a
failed storage-provider startup remains a boot error. Storage-requiring single
commands retain their existing boot guard.

Storage requests refuse at the shared component router with a typed
`CAPABILITY_UNAVAILABLE` protocol error and `missing_capability: storage`.
The existing MCP protocol-error renderer preserves that type and detail. This
allows core-only tools to run while domain storage calls fail explicitly. Known
plugin tool names from degraded-catalog metadata retain call-time refusal handlers
when storage is absent; the MCP list filter hides those handlers from discovery.
A stale client can therefore call a known domain tool and receive the typed
storage refusal without advertising an unavailable SDLC tool.

The former missing-vocabulary panic is a startup error when plugin-contributed
tools are active and neither active nor bundled vocabulary is available. A
core-only MCP startup logs one diagnostic naming
`bundle.metadata.action_capabilities` and `plugin_vocabulary`; later plugin
capability-gating calls refuse with the same typed missing-capability contract.
Active vocabulary takes precedence over bundled fallback. Empty action mappings
in an otherwise present older vocabulary retain their documented compatibility
warning. No domain action becomes authorized merely because vocabulary is absent.

## Cross-references

- [Plugin environment and stdio transport](../plugins/environment-and-transport.md)
- [Bundled plugin architecture](bundled-plugins.md)
