# Explicit local store selection

Decision: **REFUSE** explicit `--db` or
nonempty `WEFT_DB` when an invocation uses provider storage and its active owner
does not declare `consumes_local_store: true`. Fail before the readiness ping and
command dispatch, naming the provider and explaining that its own configuration
and credentials control storage; a local filename cannot select a remote store.
Removing the flag and unsetting the environment variable deliberately accepts
that provider's storage. Activating a local-store-consuming provider permits
local selection. The host does not silently switch providers.

We rejected **NARROW/rename**: local operators already depend on `--db`, and
`WEFT_DB` is a frozen plugin environment contract. Renaming only the host flag
would leave the existing environment-selection hazard; migrating both would
break local integrations. Refusal preserves working local selection while
making an unsupported explicit selection fail closed.

## Project scope and MCP installation

A local store requires an established project. Root resolution walks physical
ancestors and recognizes Git and explicit `.weft/project-root` markers. Outside
HOME, an empty `.weft` or recognized legacy project scaffolding also qualifies
when user-state markers are absent. `weft init` can mark an existing project
while preserving its configuration and data. A project-dependent command without
a project returns `NO_PROJECT_STORE`, with guidance to enter or initialize one.

New MCP entries launch without `WEFT_DB`. An explicit `--install-db` is saved
as the server’s `--db` argument. Reinstalling an entry with the old HOME default
reports the migration and preserves the database. A no-project MCP session can
serve documentation, configuration, and account tools. Its project-store calls
return `NO_PROJECT_STORE`.

## Implementation boundary

`internal/cli/root.go` carries explicit selection separately from the resolved
path through both early catalog boot and parsed Cobra boot. Nonempty `WEFT_DB`
still overrides `--db`. A default path alone is not explicit, and an explicitly
passed flag is explicit even if empty or equal to the default.

`internal/app/storage_read_guard.go:prepareStorageReadiness` checks
`ComponentRouter.StorageProviderConsumesLocalStore()` after ownership selection,
at the same seam as the existing missing-local-store read guard. Neither provider
name nor transport determines the policy. Both `plugins/weft-local/plugin.yaml`
and `internal/app/testdata/cloud-manifest.json` declare `stdio`; only the local
manifest declares `consumes_local_store`. The second manifest is a test fixture
for a remote storage provider; a real provider declares its own capabilities.

This guard covers application boot requiring provider storage, including the
CLI's dynamic catalog and fallback initialization, and MCP boot. MCP retains its
existing fail-closed degraded-server reporting on boot errors. Help and commands
that do not initialize the application do not acquire provider storage solely
to validate a flag. Scheduler and worker loaders also apply the absent-store path policy below.
Unsupported explicit selection against remote owners remains an App guard; this
is not a general audit of sync, auth administration or runtime provider reloads.

## Initialized canonical store: empty reads without creation

This refines the **operator decision of 2026-10-09**, “A read of a missing store
at the project's own canonical store path returns an honest empty result with
next-step guidance; every other missing path still refuses, with an actionable
message,” with the **coordinator amendments of 2026-10-10**: retain existing-empty
scope parity and the pre-boot init suggestion, and keep persistent MCP boot stat-only. Missing-store refusal governs reads,
not persistent process health or writes.

The host owns this decision in `internal/storepaths/read_policy.go:EvaluateRead`,
using only path facts and the initialization marker. App preparation and readiness,
MCP boot, scheduler loading and worker loading share that helper. The normalized selected path must equal
`storepaths.ForProjectStore("", root).ProjectDB()`, and
`<root>/.weft/config.json` must resolve to a regular file. CLI root discovery
continues to use `findProjectRoot`; MCP uses its existing projectRoot and
`WEFT_PROJECT_ROOT` context. The selected database path does not discover a new
root. Relative paths and symlink aliases are normalized in the same way on both
sides of the comparison; permission and link-resolution errors are not absence.

Explicitness is irrelevant to this exception: default selection, `--db`,
`WEFT_DB`, and an MCP installation's `--install-db` naming the canonical file all
qualify. The installer saves explicit selections as `--db`. The separate refusal for explicit local
selection against a provider that does not consume local storage remains first.

For an initialized canonical absence, the CLI/MCP host opts into path policy and
skips the materializing readiness ping. It passes a scoped boot grant using the
[Selected Store Read Policy](../plugins/environment-and-transport.md#selected-store-read-policy).
The weft-local storage owner answers authorized reads through `LazyHandle.ResolveRead`
without opening SQLite, creating a file, or running migrations. It owns the empty
result and error semantics, not the canonical discriminator. There is no new
host/plugin protocol method. Empty project catalogs include plugin-owned next-step
guidance naming `weft projects create`; the existing neutral CLI envelope renders
that advice. Absent and existing-empty catalogs receive identical guidance.

Read behavior matches a migrated existing-empty store: bare `projects list` is
empty with exit 0; tasks/releases/epics/journeys lists with `--all-projects` or a
project ID are empty with exit 0, while their bare forms retain
`WORKSPACE_SCOPE_REQUIRED`. Entity GETs return the same not-found code and message.
Search and predicate reads retain their empty-result semantics and validation.
None of these absent-store reads creates the file. The workspace resolver has no
missing-only exception.

Other missing CLI read paths still refuse before dispatch. A typo refusal names
both the selected path and this root's canonical store path. An uninitialized Git
directory retains `no weft project found / Try: weft init` before plugin boot,
without creating a marker or store. Project creation refuses there too; after
init, discovery supplies the creation next step. Typed expected path refusals do
not print plugin startup inventory; genuine plugin startup failures retain their
diagnostics.

Existing files are never classified as absent. Migrated empty stores list empty
for valid scope; permission, corruption, foreign lineage, and incompatible schema
failures remain visible. Writes use the one original lazy opener. Quest-only runs
still leave the project store unmaterialized.

A long-lived MCP server boots without opening the selected store, including a
missing typo or an uninitialized canonical path. Store-independent tools remain
available. Each storage read re-observes presence: initialized canonical absence
returns the plugin's honest empty view, other absence returns a tool error with
the host's actionable message. Refused and empty views belong to one request, not
the process. A same-server write uses the original lazy opener at whichever path
is selected, including an alternate filename, and the next read sees its data.
Preparatory reads in write requests retain normal write resolution. Existing-file
corruption/incompatibility is reported on storage use; persistent boot does not
issue a materializing readiness ping. Single-verb CLI read/write behavior stays
unchanged.

Scheduler and worker loaders apply the same policy before activation. They inspect
the selected daemon owner's `consumes_local_store` declaration, use their supplied
root for default selection, and preserve `WEFT_DB` precedence over `--db`. Both
loaders boot for missing paths; a storage read through the loaded manager returns
empty only for initialized canonical absence and otherwise refuses with the host
message. Existing files open normally. Remote/non-consuming owners bypass local
path inspection; credential/trust rules remain authoritative.
`plugin.ApplySelectedStoreReadPolicy` carries the host decision in the reserved
[Selected Store Read Policy](../plugins/environment-and-transport.md#selected-store-read-policy)
key, including a versioned refusal message.

Auth App startup, workspace reads and one-shot daemon reads apply
local-owner admission before activation. weft-local evaluates the same rule at
first storage access for raw launches and embedded lazy stores. Present
selections open in SQLite's existing-file mode. Direct writable constructors
admit canonical creation. The cost and worker observation bridges return empty
responses before resolving SQL backends. A deliberate write, including worker
registration, can create the explicitly selected store.

## Core-owned stores retain their actual paths

Core-only `quest` invocations skip provider-storage readiness and this refusal.
`quest.db` remains beside the effective selected path for either provider kind.
A mixed/provider-storage invocation fails rather than using only the core half
of an unsupported selection.

`daemon.db` does not follow this override. `ResolveDaemonBindings` in
`internal/app/daemon_bindings.go` resolves the host reader to
`<projectRoot>/.weft/daemon.db` (for a daemon owner that declares local worker
lifecycle; see [daemon-owner-bindings.md](daemon-owner-bindings.md)), matching
`plugins/weft-local/pluginserver/bridge_daemon_worker.go:workerEscalationCreator.ensureStoreLocked`.
`internal/storepaths/paths.go` explicitly documents that exception. This fix
preserves it and corrects the flag help; it does not migrate daemon storage.
Tests seed distinct real daemon databases at both locations and verify that the
host still reads the project-root database under either storage declaration.

## Other provider environment variables

The host injects `WEFT_DB` as one of the `NeutralEnvKeys`; there are no host
`WEFT_DB_PATH` references, and the default ambient-environment allowlist does not
pass `WEFT_DB_PATH` through. A provider that reads a differently named variable for
a local path will not receive it by exporting it; it must read the neutral keys.

This fix does **not** establish whether `WEFT_PROJECT_ROOT`, `WEFT_PLUGIN_CONFIG`,
or any other host flag has a similar partial-application problem. Those audits
are outside this task.

## Verification

Run `make build` first, then:

```sh
go test ./internal/cli -run '^TestExplicitStoreSelectionCLI$' -count=1 -v
go test ./internal/app -run '^TestExplicitStoreSelectionPreservesCorePaths$' -count=1 -v
```

The CLI test builds and runs the actual `cmd/weft` binary, isolates HOME and
configuration, and checks stdout/stderr/exit code. The alternate storage fixture
runs the real local plugin binary with a storage-only manifest that omits the
local-store capability. It never loads another provider's code or credentials. Tests also
exercise fallback initialization, default remote boot, environment precedence,
local writes followed by persisted reads, and core-only quest selection.
All mutation/write verification uses isolated local stores, never a live tenant.

Existing remote auth/review MCP fixtures now omit explicit `WEFT_DB` selection;
their temporary HOME and fixture servers provide isolation. Their original
auth/review assertions remain intact instead of accidentally exercising the
new degraded startup error.

## Scheduler ownership follows the selected local store

The scheduler host reuses its one resolved daemon owner and store selection for
admission and runtime composition. For a local-store owner it holds
`<canonical-selected-store>.scheduler.lock`, plus the project root's
`.weft/daemon.lock` for scheduler PID publication/cleanup. Different roots sharing
a store cannot schedule concurrently, and one root selecting two stores cannot
overwrite its own running scheduler's PID. For a provider without a local store,
the root lock covers only that local artifact; the provider must enforce
single-scheduler ownership server-side across roots/hosts.

Canonicalization uses the existing physical-prefix/missing-suffix normalizer.
Immediately before admission, the host rechecks the captured canonical spelling
and refuses changed resolution rather than selecting again. The plugin opens its
store lazily, so the store leaf and physical parents must continue naming the same
store through lazy opening, the scheduler run and plugin replacements. Quiesce
holders before topology changes or administrative lock-file replacement. No
continuous pathname monitor or distributed lock is implied.
