# Bundled Plugins

How plugins shipped *inside* the host binary are turned into ordinary
plugin sources at runtime. Bundling is the **no-privileged-plugin**
design: a plugin that ships with `weft` is a **distribution artifact, not
an in-process privilege**. The local SDLC plugin (`weft-local`) is bundled
out-of-box so weft is useful on first run — but it is
bundled-but-**unprivileged**, materialized to a cache, discovered like any
other plugin, and driven as a **subprocess over the
`core/plugin/transport` stdio wire protocol**. There is no special path and
no in-process composition for it.

The mechanism has four parts:

| Part | What it provides |
|-------|--------------|
| **Packaging** | `embed.FS` packaging + verify gate, the materializer + cache, and discovery precedence (bundled discovered like any other source). |
| **Standalone binary** | `weft-local` is a standalone stdio plugin **binary** (the bundled `bin/` payload), not in-process Go composition. |
| **Default boot over stdio** | The **default** boot path drives the bundled local plugin over stdio; it does not wire the local plugin through the in-process `EmbeddedTransport`. (The `EmbeddedTransport` type still exists for the sanctioned in-process composition roots — see below.) |
| **Daemon over the wire** | The host **daemon** (worker + default scheduler mode) drives the SDLC plugin entirely over the wire — see [daemon-stdio-protocol.md](daemon-stdio-protocol.md). |

> **Not privileged, not in-process.** The local SDLC plugin is **not**
> registered in process — it is not privileged, special-cased, or
> indistinguishable from core. If you read older notes that call the
> embedded local plugin "privileged" or "in-process", that language is
> stale: the host boots it as a real subprocess through the same
> machinery a user-installed or project-local plugin uses.

## The problem it solves

Core boots through the *same* plugin machinery a user-installed or
project-local plugin uses, with no special path. The packaging + discovery
half of that materializes a bundled plugin to a cache and discovers it like
any other plugin.
P3 then switched the default boot path to stdio — the bundled local plugin
runs as an ordinary subprocess, no longer wired through the in-process
`EmbeddedTransport`. P4 drained the daemon's last in-process SDLC
composition onto the wire, and the services track then removed the remaining
production plugin imports from the host: `internal/app`, `internal/cli`,
`internal/mcp` and `internal/pluginruntime` import no plugin package, their
core-purity allowlists are empty, and the exit gate
(`tools/lint-core-purity/exit_gate.go`) forbids a new `KEEP-PERMANENT-COMPOSITION`
entry. The embedded storage and daemon initializers that once composed the plugin
in-process were deleted as dead code.

The `EmbeddedTransport` **type** survives for host-owned in-process surfaces: the
core quest bundle (`internal/app/app_quest_core.go`) and built-in gate registration
(`internal/plugin/register_gates.go`).

## The pipeline

```
build (stage)  →  embed.FS  →  materialize  →  cache  →  discover  →  load
   #495            #495          #497         #497      #498        #499
```

1. **Stage + embed** (`internal/plugin/bundled/`, `internal/scripts/stage-bundled-package`).
   `make stage-bundled-package` writes the plugin's manifest, assets, and a
   committed `bin/weft-local.placeholder` into `internal/plugin/bundled/staged/`
   plus an `inventory.json`. The **real** platform binary is the gitignored
   `bin/weft-local`, produced by `make build` / the `stage-bundled-binary`
   target — it is compiled in at host-build time, not committed. The staged
   tree is exposed as a read-only `embed.FS` (`bundled.FS`) compiled into the
   host binary. `make verify-bundled-package` re-runs the staging into a temp
   dir and fails if the committed tree or inventory diverges, the binary
   inventory slot is empty (the placeholder must be present), or the aggregate
   exceeds the cap declared in `internal/plugin/bundled/bundledcap.MaxAggregateBytes`
   (currently 50 MB); the real gitignored binary is excluded from the diff. The verify target is **side-effect-free** (regenerates
   via `STAGE_BUNDLED_OUT_ROOT` into a tempdir; it must never dirty the
   working tree). The staged `bin/` placeholder is force-tracked past the
   global `bin/` gitignore via a scoped negation — otherwise it is absent
   on a clean checkout and the verify gate fails (the bug fixed in #495).

2. **Materialize + cache** (`internal/plugin/bundled_materializer.go`,
   `bundled_cache.go`). `MaterializeBundled(logger)` extracts `bundled.FS`
   into a content-addressed version cache directory, keyed by plugin name,
   and returns one `DiscoveredPlugin{Source: SourceBundled, …}` per bundled
   plugin.
   - A nonempty `WEFT_BUNDLED_PLUGIN_CACHE` selects the `-v2` sibling of that
     path. Otherwise the root is `<WEFT_RUNTIME_DIR>/cache/bundled-plugins-v2`
     with a runtime override, or `$HOME/.weft/cache/bundled-plugins-v2`.
     The sibling's parent must be writable for cold materialization.
   - The live materialized entry is one directory per distinct content
     payload: `<manifest-version>-<payload-digest16>`. The payload digest is
     computed from the staged-relative file list and each file's SHA, using
     the embedded runtime binary bytes for `binary:` and the staged inventory
     for non-binary files. Two host builds that share the same manifest
     version but embed different plugin binaries therefore materialize into
     different sibling directories and coexist without cache thrash.
   - Verified warm reuse leaves marker bytes and cache directory mtimes untouched.
     Cleanup runs only after materialization or repair, keeping the current
     content directory and evicting siblings whose marker time (or directory
     mtime fallback) exceeds the bundled-cache TTL. The legacy `last_used_at`
     field now means last materialized: warm reads do not renew sibling TTL.
     This avoids filesystem writes on every read; the trade-off is that an old
     sibling can expire despite recent reuse. The worst case is a cold
     re-extraction when that host build next needs it.
   - `.weft-materialized.json` stores version, full `content_digest`, legacy
     `last_used_at`, and checksums keyed by `staged/<plugin>/<relative-path>`;
     disk paths inside an entry omit that prefix. The marker itself is outside
     the payload digest. The sorted-pair reducer shared by materialization and
     the offline isolation probe hashes relative path, NUL, lowercase file SHA,
     newline. The runtime executable SHA comes from embedded bytes; inventory
     supplies other checksums. The read-only identity API never materializes.
     A matching checksum proves content, not the writer. Under KB bb3495e4,
     [the isolation checker](../../tools/check-runtime-isolation/README.md#cache-content-provenance-and-whole-run-correlation)
     excludes complete validated foreign weft-local content only with no own-entry
     write and no unattributable cache write in the entire observed run; either
     veto retains every cache delta. A missing real staged binary disables cache
     exclusions. Normal sibling eviction follows successful extraction, and
     removed-plugin pruning follows `if wrote`. A future prune-without-own-
     materialization regression (including regressed isolation in the manual
     `tools/prune-bundled-cache` tests), or a leaked non-tree fixture bundle, can
     still be classified foreign. Auth refreshes remain findings with no content reads.
   - A persistent regular `<root>/<plugin>.lock` file guards materialization
     and cache eviction. Weft exclusively locks the open handle with `flock`
     on Unix or `LockFileEx` on Windows. Contenders wait up to five seconds
     during materialization. Pruning skips busy plugins. Close or process exit
     releases ownership. Weft preserves the file and its inode. Use a local
     filesystem with working kernel file locks.
   - Older hosts continue using their unsuffixed cache. New hosts leave that
     tree alone, including any legacy lock directories and payloads. If both
     hosts run, give them the same base setting or physically separate caches.
     After all old hosts, daemons, and workers are stopped, reclaim the old cache
     by removing only `$HOME/.weft/cache/bundled-plugins`,
     `<WEFT_RUNTIME_DIR>/cache/bundled-plugins`, or the unsuffixed explicit
     override, whichever the old host used. Keep the `-v2` sibling.
   - Five structured slog events are emitted for observability:
     `cache-hit`, `cache-miss` (with duration), `cache-override`,
     `checksum-failure`, `stale-artifact-replacement`.

3. **Discover like any other source** (`internal/plugin/discovery.go`,
   `manager.go`). `DiscoverAll` calls `MaterializeBundled` and folds the
   bundled plugins into the discovery set with name-dedup. Disabled-plugin
   config (`DisabledSetFromConfig`, keyed on `Manifest.Name`) suppresses a
   bundled plugin identically to any other source — there is **no special
   case** that promotes the bundled plugin. **Distinct precedence
   mechanisms** apply (see [Precedence](#precedence-three-mechanisms) below):
   discovery name-dedup, component-ownership rank and capability resolution.

4. **Load through the unified path** (`internal/app/app_plugins.go::initPlugins`).
   The boot loader consumes the bundled `DiscoveredPlugin` through the same
   `PluginManager.Load` path as every other source, resolving the
   materialized cache `Dir` to a startable handle. No bundled-specific
   short-circuit, no hard-coded path.

## Precedence (three mechanisms)

Precedence is **not** a single ladder. Three mechanisms operate at different
layers: discovery orders bundled-vs-embedded **differently** from component
ownership and the capability registry, intentionally. Each is described against
its code below.

### 1. Discovery name-dedup (`DiscoverAllIncludingDisabled`)

`DiscoverAllIncludingDisabled` (`internal/plugin/discovery.go`) builds the
loaded plugin set by manifest name. Each project and user directory scan
ignores dot-directories, including hidden install staging and backup copies.
If two candidates in one directory scan declare the same manifest name,
discovery fails with both absolute paths. Default and strict discovery both
return this error before cross-source selection, even when another source
would shadow the name. Default discovery still logs and skips malformed
manifests. Ad hoc inspection uses the same disk scan.
Entries labeled `user` and `installed` come from the same user directory
and share its manifest-name check.

Across sources, discovery keeps the first entry for each name in this order:

```
project disk  →  user disk (user/installed)  →  bundled  →  embedded stubs
```

So for a name present in more than one source, the winner is
**`project > user/installed > bundled > embedded`**. This ordering
puts **bundled ahead of embedded**: the default boot path no longer
serves the local plugin through the in-process embedded transport, so a
same-named embedded entry is now only a metadata-only *stub*. A bundled
plugin — which ships a real subprocess binary — must therefore shadow a
same-named embedded stub or the host would boot a no-op. `weft-local` is in
`embeddedPluginDirs` **and** shipped as a bundled binary; the bundled copy
wins discovery, and the embedded `weft-local` stub never reaches the loaded
set. (Verified: `go test ./internal/plugin -run TestDiscoverAll`.)

`weft plugin list` reports the resolved directory alongside the source for
each row. The table shows `-` for an embedded entry. The host-owned JSON
array from `weft plugin list --output-format json` uses a `directory` string,
empty for embedded entries. Discovery and cache diagnostics go to stderr.

### 2. Component-ownership rank (`pluginSourceRank` → `Reconcile`)

When two **differently-named** plugins both declare the same component
(`gates`, `storage`, `tools`, …), `PluginManager.Reconcile`
(`manager_reconcile.go`) picks one owner using `pluginSourceRank`
(`precedence.go`):

```
project  >  user/installed  >  embedded  >  bundled     (values: pluginSourceRank)
  equal rank, auth only: consumes_credentials=true wins
  equal rank, review only: more DISTINCT non-blank declared gate types wins
  equal rank, remaining ties: alphabetical       (ties: WARN)
```

This ladder ranks **embedded above bundled** — the opposite of discovery —
but it can never make a same-named embedded stub beat a same-named bundled
binary, because `pm.plugins` is keyed by name and discovery already dropped
the same-named embedded stub before `Reconcile` runs. `pluginSourceRank`'s
embedded>bundled rung is therefore only a **cross-name** component
tie-break, not a same-name override. (Verified: `go test ./internal/plugin
-run TestPluginSourceRank`.)

Activation failure removes the failed target from published component ownership;
a later reconciliation can select a surviving lower-ranked component provider.
That routing rollback does **not** authorize silent substitution of its bundle
tools. Tool admission also retains the preferred enabled component declarations,
including failed plugins, using the same ranking as component binding admission.
If a failed preferred declarer names a tool also admitted from a strictly
lower-ranked plugin, that tool becomes a `BlockedTool` with
`BlockedByInactivePlugin`. A retained transport handle does not prove activation.
The catalog reads no schema from the failed declarer and never calls either
plugin for the blocked tool.

A retained component with `protocol_only: true` keeps its direct protocol
route active. When only those components remain, the host withholds
the plugin's bundle tools, skills and docs, including last-resort tool admission. For example,
weft-local can serve its Git protocol after losing the rest of its runtime
bindings. The Git binding follows the same component and capability
precedence rules. See the [manifest schema](../../specs/plugin/manifest-schema.md#component-types).

The MCP catalog retains a refusal definition for the shared tool name, rather
than the lower plugin's ordinary definition. Calls refuse with
`PLUGIN_TOOL_PRECEDENCE_INVERSION`, naming the failed plugin, its state, and the
activation/reload remedy; they carry no serving-plugin identity. Exactly one
precedence-inversion ERROR is announced per conflicting tool per catalog
publication. A failed tool with no surviving same-name provider stays absent;
unrelated lower-provider tools remain available. Disabled components, asset-only
plugins and nonpreferred failed bystanders gain no blocking authority. Fixing
activation, or explicitly disabling/removing the preferred declaration, restores
ordinary selection on catalog refresh. Published ownership remains routing
authority; the preferred declarations are rejection evidence only. Review-owner
activation failures keep their original cause, independently of the diagnostic
for an active review owner with an empty gate vocabulary (ADR 0008).

> **Earlier docs said "a same-named embedded plugin always wins over the
> bundled copy."** That is **stale** post-P3: at discovery a same-named
> embedded stub does *not* win — the bundled binary shadows it. Use the two
> mechanisms above.

### 3. Capability registry resolution

Manifest-declared capabilities reuse `PluginSourceRank` in
`internal/plugin/precedence.go`: **project > installed/user > embedded > bundled**.
Equal ranks resolve by ascending plugin ID, then component name. For each
opaque name, `Registry.Providers(name)` returns a copy of the effective records
in that order, or nil for absence. Only active component owners contribute.
By default one winner supplies the whole record. Omission, false and null
all select this behavior in YAML and JSON.

When every contributor declares `composable: true` on the capability, all
distinct providers are effective. `All` and `ComponentForCapability` use the
first provider. `AllProviders`, sovereignty and auth diagnostics include
secondary providers with their own trust and metadata. Daemon worker
registration stays scoped to the daemon component.

Mixed declarations refuse the entire replacement atomically. At the host
boundary, reconciliation withdraws the manifest namespace, invalidates the
runtime context and refuses managed sends and capability routing until a
clean reconcile. This also applies when a reload preserves the same owners.

Legacy direct `Registry.Register` remains replacement by capability name:
a later direct registration replaces the earlier direct record. Direct callers
have rank zero; ranked manifest contributions supersede them, and removing the
manifest reveals the latest direct record. This resolution governs capabilities
and the `ComponentForCapability` component lookup, which applies the same ordering
through `capability.Precedes`; it does not change component routing by name or the
discovery name-dedup exception above.

### 4. Install-time asset aggregation ignores component supersession (coexistence contract)

Runtime precedence does not gate which plugins contribute
**installable assets** (skills, slash commands, docs) at `weft install`
time. This is a deliberate policy: *the install pipeline does NOT filter
installable assets by active capability provider.* A plugin that is **superseded at runtime** —
i.e. it owns **zero components after `Reconcile`** because a
higher-precedence plugin won every component it declared — **still
contributes its skills and slash commands** to every install.

A plugin retained solely by `protocol_only` bindings has opted out of
this publication rule. The install path excludes its bundle and reads
assets only from eligible sources. See the
[protocol-only amendment](result-landing.md#amendment-protocol-only-git-host-component).

**Why this is intentional, not a leak.** Assets and components are
different kinds of thing. A component (`storage`, `gates`, `daemon`, …) is a
*runtime capability* — exactly one owner may serve it, so supersession must
silence the loser. A skill or slash command is a *static orientation
document*; it is not "served" and has no single-owner constraint. A
superseded plugin's orientation doc usually stays **accurate** under the
plugin that superseded it. The canonical case: once another storage plugin
is installed, bundled `weft-local` owns none of the components that plugin
declares (see `internal/app/app_plugins.go`), yet the SDLC *lifecycle* is
identical across backends, so `weft-local`'s lifecycle orientation skill remains
correct. A superseding plugin's own skill is best written as a **delta document**
read *alongside* the base orientation, not as a replacement. Pruning the superseded
plugin's assets would silently drop a document the user still wants, and it
would do so for **every** superseded plugin, not just this pair. It would
also couple the install path to the runtime component router, which
`internal/cli/install_assets.go` deliberately avoids ("We deliberately avoid
touching the runtime PluginManager here"). Weighing those costs against the
sole benefit (no "zombie" orientation doc) led to the policy: **coexistence wins.**

**The mechanics** (`internal/cli/install_assets.go` →
`internal/plugin/assets/aggregate.go`). `loadActivePluginBundles` uses
read-only discovery to select enabled plugins and withholds bundles whose
protocol-only ownership excludes them before building the asset set.
Other discovered bundles retain their ordinary coexistence behavior.
Discovery dedupes by name, so differently named providers can both survive
into the aggregated asset set.

### Plugin authors: expressing replace-vs-coexist intent

Because the install pipeline never prunes by supersession, an author who
does **not** want two skills to coexist must say so declaratively. The
aggregator (`internal/plugin/assets/aggregate.go`) resolves same-`install_as`
collisions by the **incoming** skill's `conflict_policy`:

| You want… | Do this |
|---|---|
| **Coexist** (both installed, both readable) | Give each skill a **distinct install stem** (`install_as`). This is the default outcome; weft-local's skill installs under its own stem (`weft-sdlc-workflow`), and another plugin's skill under another. No collision, both install. |
| **Replace** another plugin's skill | Set `conflict_policy: override` on your skill **and** list the target `plugin/id` in your `overrides:` array. The aggregator drops the named asset and installs yours. Omitting the required `overrides` entry is a hard error (no silent drop). |
| **Fail loudly on any collision** | `conflict_policy: error`. This is the default for **slash commands** (they have no namespace surface, so every collision hard-errors regardless of policy). |
| **Auto-namespace both sides on collision** | `conflict_policy: namespace` — renames both to `<plugin>-<id>` stems (post-rename ambiguity is a hard error). This is the **default for skills**. |

An **operator** who wants a superseded plugin to stop contributing assets
entirely has the explicit `plugins_disabled` control — disabling the plugin
removes it from both discovery-side asset aggregation and runtime
activation. That is the supported "make it stop" lever; supersession is not.

## Components are manifest data, not host code (R3 D1)

The host has **no fixed component list**. A manifest's `components:` block is
a **map-backed** `ComponentMap` (`core/plugin/component_map.go`, aliased by
`internal/plugin`): keys are extensible component names matching
`^[a-z][a-z0-9_-]*$`, declaration order is preserved through YAML/JSON
round-trips, duplicates are rejected loudly. Reconcile, ownership,
capability registration, and routing all iterate the names the loaded
manifests actually declare (`reconcileComponentsFromPlugins`) — a plugin
declaring a novel component (say `telemetry`) is reconciled, owned, and
routed with zero host changes
(`internal/plugin/arbitrary_component_test.go` is the end-to-end
regression). Before D1 the host hard-coded a fixed 10-entry component list
in several places; those are deleted, and the composition tests
(`internal/app/plugin_precedence_composition_test.go`) are catalog-driven
from the manifests themselves so a new local copy of the list cannot
reappear silently. Schema source of truth:
[`specs/plugin/manifest-schema.md`](../../specs/plugin/manifest-schema.md) +
[`specs/plugin/schemas/plugin-manifest.json`](../../specs/plugin/schemas/plugin-manifest.json).

## The shared transport (`core/plugin/transport/`)

A neutral, stdlib-only package defining the host↔plugin stdio wire
protocol: a newline-delimited JSON frame reader/writer (`bufio.Scanner`,
1 MB frame cap), a JSON-RPC-style envelope keyed by `request_id` (not
strict JSON-RPC 2.0), handshake request/response with permissive
protocol-version negotiation, the `plugin.ping` heartbeat method, a
wire-layer manifest subset (`transport.Manifest`, carrying
`protocol_version` — the canonical manifest is `core/plugin.Manifest` +
`specs/plugin/schemas/plugin-manifest.json`), and a dispatcher interface
both sides implement. It imports neither `core/plugin` nor
`internal/plugin` nor any plugin implementation — so the host (which
spawns plugin processes) and the plugin binary (which serves them) share
**one** source of truth and cannot drift. P1 defined this contract; P2
(the standalone plugin binary) and P3 (default stdio boot) now consume it
on the default path, and P4 added the `daemon` component cluster on top of
it (see [daemon-stdio-protocol.md](daemon-stdio-protocol.md)). The bundled
local plugin is reached **only** over this transport — there is no
in-process fast path left.

### Ownership: core-owned public API (decided, R4)

The R1 architecture-debt review deferred the question of whether this
package should stay under `core/plugin` (public OSS API) or move host-only
under `internal/`. The R4 decision, recorded via an approved design, is
that **`core/plugin/transport` is core-owned public API and stays exactly
where it is**:

- **It is already the ecosystem's wire contract, not host plumbing.** The
  public API `core/plugin/protocol_aliases.go` re-exports its
  envelope types as aliases; the bundled `weft-local` binary serves the
  protocol through it; and external plugin modules import it directly
  through the `wefthq.dev/weft/core` module. Go's `internal/` visibility rules would cut every
  out-of-repo plugin off from the package, forcing forked protocol
  mirrors — precisely the wire-shape drift this package exists to prevent.
- **Stability contract.** The wire-level surface (JSON field names/tags,
  envelope type constants, framing bytes, `plugin.ping` semantics,
  handshake fields) is compatibility-protected: changes must be additive
  and backward compatible, or go through handshake protocol-version
  negotiation — never a silent breaking change. `v0` pseudo-versioning is
  a legal escape hatch, not an operational strategy. Go helper APIs around
  the wire types may evolve with deprecation. The
  `tools/lint-wire-payload-shape` registry (and any equivalent an external
  plugin keeps) plus the envelope/alias contract tests are the drift fence.
- **Scope fence.** The package stays stdlib-only and owns only the generic
  wire layer: framing, envelope, handshake, heartbeat, protocol errors,
  and minimal support types (`Dispatcher`, the `transport.Manifest`
  spawn/handshake subset). `transport.Manifest` must not grow into a
  second canonical manifest API. Domain or component payloads do not
  belong here — daemon component payloads stay host-internal in
  `internal/daemon/daemonproto`, which is the precedent for non-public
  component contracts.
- **A separate transport-only Go module was considered and deferred**
  until an independent plugin-SDK release cadence exists; today it would
  add tagging/vendoring overhead for no architectural gain.

## Test hermeticity (required)

Anything that materializes the cache must isolate it, or tests pollute the
working tree and trip the deploy `git_state` gate:

- Unit tests: `t.TempDir()` + `t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", root)`.
- The e2e harness (`test/e2e/internal/e2eutil/main.go`) sets `HOME=projectDir` for
  isolation, which would put the default cache *inside* the test repo — so
  it defaults `WEFT_BUNDLED_PLUGIN_CACHE` to a tempdir outside the project
  when a test doesn't set it. (The bug fixed in #498.)

A rule of thumb that has caught clean-checkout defects here: **a test that
passes in a dirty worktree but writes cache/staged state into the repo will
fail on a fresh checkout** — verify on a clean clone, not the working copy.

## Plugin-owned boundaries (why bundling-not-privilege matters)

Because the bundled local plugin is just a subprocess reached over stdio,
the architectural boundaries are the **same** as for any external plugin:

- **Domain.** All SDLC vocabulary (task / release / design / epic /
  journey / project / decision / review / knowledge ontology) lives in
  `plugins/weft-local/`, never in the host. `make lint-core-purity`
  hard-gates the host package set against re-introducing it.
- **Process / lifecycle.** Workflow state machines, transitions, and gates
  for the SDLC domain are defined by the plugin (from `sdlc-contract` YAMLs
  + its own gate functions); the host runs them generically through
  `core/process` / `core/transition` / `core/gate`.
- **Auth boundary.** The worker credential / auth boundary is plugin-owned
  and crosses the same wire — see
  [worker-credential-auth-boundary.md](worker-credential-auth-boundary.md).
- **Storage.** SQLite (`plugins/weft-local/internal/storage/sqlite/schema.go`)
  lives entirely in the plugin. The host reaches it only over the plugin
  protocol: no non-test package under `internal/` imports `plugins/weft-local`.

For the **default boot path** a swap to any other installed SDLC
plugin changes none of the host wiring — see
[plugin-equivalence.md](../plugin-equivalence.md).

## Future installer (planned)

Bundling is a **distribution** decision, not a runtime privilege, so it is
a natural fit for an interactive installer. Today `weft install` registers
the bundled local plugin non-interactively. The **planned** extension (not
yet shipped) is to have `weft install` **prompt for bundled choices** —
which bundled plugin(s) to activate out-of-box, whether to prefer a
user-installed or project-local override, and cache location — writing the
result to config so discovery precedence (above) resolves the operator's
selection. The local SDLC plugin is the default bundled choice; nothing
about the mechanism is specific to it. (The runtime precedence +
cache-override seams this depends on already exist.)

## Bundled staging: the drift you can merge

The staged tree has **two halves with opposite wiring**, and the asymmetry is a
live hazard rather than a curiosity.

| | staged by | prerequisite of | self-heals? |
|---|---|---|---|
| **binary** (`bin/weft-local`) | `stage-bundled-binary` | `build`, `install`, `test`, `test-v`, `test-race`, `test-integration`, `test-cover`, `parity-suite` | **yes** — any build or test run restages it |
| **assets** (`schemas/`, skills, docs, `plugin.yaml`) | `stage-bundled-package` | **nothing** | **no** — only when a human runs the target |

`verify-bundled-package` catches asset drift in `check-impl`, so CI runs it on
every pull request, as well as in `.githooks/pre-push` for faster local feedback.

**Restaging preserves a built binary; the order no longer matters.**
`stage-bundled-package` recreates the asset half of the staged tree
(`internal/scripts/stage-bundled-package`), leaving the placeholder. If a built
`bin/weft-local` is present it is saved first and restored afterwards with
`cp -p`, so its bytes, mode and mtime survive, and the runtime binary is excluded
from `inventory.json` so the inventory is identical with or without it. A direct
`go test` of a package that boots the bundled plugin fails with the missing
stage-bundled-binary prerequisite named; `make` test targets still stage it.

**The consequence, which has happened:** regenerating a source schema
(`plugins/weft-local/schemas/tasks.json`) without restaging leaves
`internal/plugin/bundled/staged/weft-local/schemas/tasks.json` stale. The host
generates its CLI and MCP help from the **staged** copy, so **the shipped binary
keeps the old help while source review shows the fix**. `verify-generated`
passes — it only compares source against the generator. On 2026-07-26 two merged
PRs corrected the `weft tasks create` help text and no user could see it; source
was 15,755 bytes with the new wording, the staged copy 15,309 bytes without it.

**If you change anything under `plugins/*/` that is not Go code:**

```bash
make stage-bundled-package    # regenerate staged tree + inventory
make verify-bundled-package   # must pass
```

and then **prove the change reached a user**, because a green verify target and
correct CLI output are different claims:

```bash
make build && weft <your command> --help   # confirm the new text appears
```

The binary half already got this treatment: `Makefile:44-49` records why
`install` gained `stage-bundled-binary` — *"a bare `make install` … would
otherwise embed a stale plugin binary."* Identical hazard, one half fixed by
wiring the prerequisite, the other still manual. Making `stage-bundled-package`
a prerequisite of `build` would close it symmetrically; that fix is still not
done. CI now makes asset drift *detectable* on every pull request, but does not
stop drift occurring or self-heal it because `stage-bundled-package` remains a
prerequisite of no target.

## Operator commands

```bash
make stage-bundled-package    # regenerate the staged tree + inventory
make verify-bundled-package   # fail if committed tree/inventory drifts or exceeds cap
weft docs get --topic bundled-plugins   # runtime/user-facing doc (precedence + cache config)
```

## Where to look next

- [`internal/plugin/bundled/doc.go`](../../internal/plugin/bundled/doc.go) — the embed inventory surface
- [`core/plugin/transport/doc.go`](../../core/plugin/transport/doc.go) — the wire-protocol contract
- [plugin-equivalence.md](../plugin-equivalence.md) — why every plugin source is treated uniformly
- [transition-gate.md](../transition-gate.md#deploy-gate-where-it-runs-and-how-to-trigger-it) — the `git_state` gate that hermeticity protects
- `internal/mcp/docs/bundled-plugins.md` — the runtime `weft docs` topic (user-facing precedence + cache config)
