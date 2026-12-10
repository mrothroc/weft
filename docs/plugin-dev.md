# Plugin Development Loop

This document describes the developer iteration loop for weft plugins —
specifically, how to edit a plugin (e.g. an installed storage/review plugin), rebuild it, and
get the new code running in your live Claude Code MCP session without
restarting the session.

For plugin architecture and component ownership, see
[plugin-equivalence.md](plugin-equivalence.md). For the host-side lifecycle,
see [architecture.md](architecture.md). For migrating an existing CLI
command group from the host to a plugin (the v8.6 pattern that moved the
SDLC commands — tasks, releases, designs, projects, epics, journeys, code,
knowledge — off `internal/cli` and onto plugin-owned tools dispatched via
`internal/cli/pluginproxy/`), see
[`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md).

## The pain this replaces

Before v7.2.1 P13, the loop looked like:

1. Edit plugin source.
2. `make build` in the plugin repo.
3. `cp dist/<name> ~/.weft/plugins/<name>/bin/<name>` by hand.
4. Quit Claude Code entirely.
5. Re-open Claude Code.
6. Wait for MCP handshake.
7. Re-establish your context.

Steps 3-7 happened on every iteration. The two big sources of friction:

- `weft plugin install <local-source-dir>` copied the source tree but never
  compiled the binary, so step 2 + step 3 were forever.
- `weft plugin reload <name>` did not exist; the MCP host caches the stdio
  child process and there was no way to ask it to respawn one plugin in
  isolation, so step 4-7 were forever too.

## The new loop

```bash
# 1. Edit plugin source (in the plugin repo).
$EDITOR cmd/<plugin-name>/...

# 2. Re-install. The installer detects the Go source layout (go.mod +
#    cmd/<plugin-name>/main.go) and runs `go build` automatically before
#    copying the produced binary into ~/.weft/plugins/<name>/bin/<name>.
weft plugin install . --force

# 3. From INSIDE the running Claude Code MCP session, invoke the
#    in-host reload action. (Run via Claude Code's MCP tool UI.)
mcp__weft__config action=reload_plugin name=<name>
```

That is the loop. Three steps, no quit, no restart.

## `weft plugin install <path>` — build during install

When the source directory matches the Go-plugin layout — `go.mod` at the
root and `cmd/<plugin-name>/main.go` underneath — the installer:

1. Runs `go build -o dist/<plugin-name> ./cmd/<plugin-name>` in the source
   directory.
2. Copies the produced binary into the install staging directory at
   `bin/<plugin-name>`.
3. Continues with the existing full-directory copy + atomic rename into
   `~/.weft/plugins/<plugin-name>/` (or `.weft/plugins/<plugin-name>/`
   when `--project` is set).

The build runs **before** the atomic rename, so a build failure leaves the
previous install untouched. There is no half-installed state to clean up.

Edge cases:

- **`go.mod` is present but `cmd/<plugin-name>/main.go` is missing.** The
  installer errors out with a clear message rather than silently shipping a
  manifest-only install of a stdio plugin that would fail at handshake.
  Either fix the layout, fix `manifest.name`, or pass `--no-build`.
- **No `go.mod`.** The installer assumes a pre-built/non-Go plugin and copies
  the full source directory without compiling it. The manifest-selected binary
  and every declared bundle asset must already be in that directory.
- **`--no-build`.** Skip compilation even when a Go layout is detected; the
  full directory is still copied. Useful for offline, pre-built, or signed
  packages.

## Project-local verification without `make install`

The supported isolation path is a project-local package install:

```bash
# Run from inside the target project (the nearest parent containing .git or
# .weft is the destination project root).
weft plugin install /absolute/path/to/complete-plugin-package \
  --project --force --no-build --no-sync-assets
```

`--no-sync-assets` preserves this recipe's project-local isolation on a shared
machine: without it, the otherwise deliberate install-time sync refreshes and
prunes user-global managed client assets (skills/slash-commands) for every
configured AI client; omit the flag for normal global installs.

This recursively copies the **entire** source directory into a temporary
staging directory and atomically replaces
`<project-root>/.weft/plugins/<manifest.name>/`. It does not change the copy in
`~/.weft/plugins/`. `plugin.json` is preferred when both manifest formats are
present; otherwise the package root must contain `plugin.yaml`.

`--no-build` above is for an already-built package. If the package root instead
contains `go.mod` and `cmd/<manifest.name>/main.go`, omit `--no-build`: the
installer runs `go build -o dist/<name> ./cmd/<name>` and stages the executable
as `bin/<name>` before the atomic replacement.

A complete package contains all of the following at paths relative to its
root:

- the manifest (`plugin.json`, or legacy `plugin.yaml`);
- the executable selected by `platforms[GOOS/GOARCH].binary_path`, falling back
  to `entry_point` when no matching platform entry exists;
- every file named by a `bundle` path, including tool `schema_path`, docs,
  skills, and slash commands.

The installer copies the full tree. For `plugin.json` packages it can also
hydrate a missing tool schema from another location inside the supplied source
tree, but it does not synthesize or fetch docs and other bundle assets. Treat
the package layout—not hydration—as the contract. **A manifest plus binary is
not a valid package.**

### Installing a complete package

Point the installer at a complete package tree: the manifest, the runtime binary
it selects for this platform, the tool schemas at the path the manifest declares,
and every declared doc and skill. If your plugin repository has a packaging target
that assembles that tree, use it: extract the archive for the current
`$(go env GOOS)/$(go env GOARCH)` into a temporary directory and pass that
directory to `weft plugin install ... --project --force --no-build`. Do not point
the installer at a source directory that lacks those assets and expect it to
produce a complete package.

Run the verification command from inside the target project and distinguish the
answering provider by response **shape and provenance**, never by result count. An
assertion on zero or nonzero results alone does not prove which plugin answered.

## `mcp__weft__config action=reload_plugin name=<name>` — in-host reload

Reloads a single plugin in the running MCP host without restarting Claude
Code's MCP session. Internally this:

1. Closes the plugin's `Transport` — for stdio plugins this terminates
   the child process via the existing graceful shutdown (SIGTERM then
   SIGKILL after timeout).
2. Removes the in-memory `ManagedPlugin` entry so the next load is clean.
3. Re-reads the manifest from `~/.weft/plugins/<plugin-name>/` so
   `plugin.yaml`/`plugin.json` edits (new components, new env declarations,
   new binary path) take effect on reload.
4. Re-creates the transport — for stdio that means spawning a fresh child
   process via the new binary at `bin/<plugin-name>`.
5. Re-activates every component that was active before reload, preserving
   the previous `Env` and `BlockedEnv` (credential scoping) from the
   original load.
6. Refreshes the host's `bundle.Tools[]` slice against the new transport
   and fires the `OnToolsChanged` listener, which causes the MCP server to
   emit `notifications/tools/list_changed` to the connected client. (This
   path already exists for the ownership-flip / login-logout hot reload
   that landed in v7 P4 Phase 7.)

The action returns a JSON result with:

- `plugin`: the reloaded plugin's name
- `new_version`: the manifest version after reload (so you can see if your
  manifest edit took effect)
- `previously_active_components`: components that were active before reload
- `reactivated_components`: components that successfully re-activated.
  If this is shorter than `previously_active_components`, the new binary
  failed handshake on one or more components — surface the result to the
  operator so they can see which.

### Constraints

- **Embedded plugins cannot be reloaded.** Their code is compiled into
  the `weft` host binary; a reload would need a fresh `weft` build, which
  defeats the purpose. Reload returns an error in this case.
- **Renames are rejected.** If the manifest at the install location
  declares a different `name` than the one being reloaded, the reload
  fails. Reload is not a way to swap in a different plugin under the same
  install path; uninstall and reinstall for that.
- **Cross-plugin dependencies are NOT re-validated.** The plugin was
  already accepted into the manager at first load. Reload assumes deps are
  still satisfied; if you've installed a new plugin whose deps would
  conflict with the reloaded plugin, restart the host instead.

## `weft plugin reload <name>` — CLI subcommand

The CLI runs in a **separate OS process** from the MCP host (the long-lived
`weft mcp` child of Claude Code). The CLI subcommand therefore cannot reach
into the running host's plugin manager to restart its stdio children. What
the CLI subcommand does:

1. Verifies the named plugin is installed at the expected location.
2. Prints the exact MCP tool invocation the operator should run from inside
   Claude Code to perform the in-host reload.

This intentional limitation keeps the CLI honest. Operators who try
`weft plugin reload <name>` from a terminal don't get a silent no-op or a
false "reloaded" message — they get the next instruction (the MCP tool
call) printed back to them.

## Known Claude Code-side gap

There is a related Claude Code-side bug that this PR cannot fix because it
lives upstream of weft. Documenting it so you don't waste cycles chasing
it:

**Symptom.** `/mcp reconnect` re-establishes the connection to the weft
MCP server, but the Claude Code client does NOT refresh its
**deferred-tool registry** on that signal. Tools that were previously
marked unavailable stay marked unavailable for the rest of the session
even though the host correctly re-publishes them.

**What this means for the plugin dev loop.** If your reload changes the
**behavior** of an already-available tool — most plugin iterations — the
new behavior is visible immediately after the reload action and you're
done. But if your reload introduces a **new tool** that wasn't available
when the session started, that new tool will not appear in Claude Code's
tool list until the operator restarts Claude Code entirely (not just the
MCP connection).

**Why the host can't fix this on its own.** weft correctly emits
`notifications/tools/list_changed` after every plugin ownership flip /
reload / capability change (see `internal/mcp/server.go`'s
`refreshToolsByCapabilities`, which calls `s.SetTools(...)`). The MCP
spec says clients should react to that notification by re-reading the
tool catalog. Claude Code reads the catalog but does not refresh the
deferred-tool registry — that's a separate client-side data structure.

**Status.** Tracked upstream. Until it is fixed, plugin authors adding
brand-new tools should expect a one-time full Claude Code restart per
tool addition. Plugin authors changing tool **behavior** (handlers,
schemas of already-registered tools) get the full benefit of in-session
reload.

## Init response diagnostics

Plugin activation and recovery keep the shared 10 second init response budget.
It starts after the host writes the init frame; discovery and process creation
are outside that timer. Progress does not extend it. There is no deadline
configuration override.

The bundled child emits optional `WEFT_INIT_PROGRESS` records on stderr before
and after named startup operations. Stdout remains the unchanged wire protocol.
The host redacts and retains a bounded phase history independently of its stderr
tail. On timeout it logs an ERROR before teardown, with `init_phase`, active
elapsed time and `init_phase_timings`, and includes the phase in the returned
error. The CLI writes that ERROR to stderr, so existing e2e command capture
includes it. The AS failure formatter prints only the first 512 bytes: the active
phase is early, but a long timing list can be truncated in the printed failure.

Completed durations use child monotonic time. Parent durations are inclusive and
must not be summed. Running elapsed time is labeled `wall_clock_estimate`, with
clock anomalies reported explicitly. Phase means the last reported active
operation, not a sampled stack: a delayed stderr relay can delay observation.
Before any marker the fallback is `process_bootstrap`; with no active marker it
is `awaiting_init_response`. Legacy plugins need not emit records.

Version 1 records carry sequence, phase, event, started_unix_nano and elapsed_ns.
Use fixed operation labels, paired begin/end events and no arguments, paths,
credentials or configuration values. Begin is written before the operation.
The host accepts at most 4096 bytes per record, 64 phases and depth 8; invalid or
excess records are counted and diagnostics are marked truncated. Collection is
best effort and does not affect protocol compatibility.

The bundled plugin gives optional Git common-directory discovery a shared three
second startup budget, plus a 100 millisecond pipe wait limit. Timeout emits a
WARN on child stderr with the root directory and elapsed budget time in
`elapsed_ms`. The `elapsed_scope` field distinguishes a shared startup batch
from a single lookup. Unavailable repository identities are omitted. Already
verified identities and explicit canonical project/review roots remain trusted.
Implicit external linked-worktree access without verified identity is refused,
for both review reads and documentation generator admission. Explicitly configure
a trusted review root or restart after contention clears; no parent directory or
unverified path is implicitly admitted. Per-request candidate Git discovery has
the same three second limit. Ordinary non-repository failures remain quiet.

This bounds Git subprocess waiting, including inherited output descriptors; it
does not bound arbitrary filesystem stalls or establish the cause of a prior
slowdown. Rebuild both host and bundled child for phase evidence on a new run.
