# Maintenance intent journal

The maintenance intent journal is the host's record of which weft processes are
live, and of any maintenance an operator plans to run. It is the coordination
point for owner maintenance (for example an escalation-ownership migration): a
coordinator publishes an *intent*, and every weft process that would start new
work on a covered source sees it and refuses.

The journal only **denies**. It never grants a process access to a source and
never starts a maintenance session. Owner stores keep their own fail-closed
write-path fences (`internal/sqliteguard` maintenance sessions; see
[`internal/daemon/escalation/AGENTS.md` § Owner migration maintenance](../../internal/daemon/escalation/AGENTS.md#owner-migration-maintenance)),
which stay authoritative whatever the journal says.

The code is `internal/daemon/maintenance` (`cohort*.go`), with the host entry
points in `cohort_host.go`.

## Where it lives

The journal is a directory under the **effective runtime root**:
`<runtime root>/maintenance/`, holding an enrollment lock and an index. Its
location comes from `runtimepath.Current()`, so an explicit runtime root
(`WEFT_RUNTIME_DIR`) relocates it exactly like worker records and managed
workspaces ([worker-lease-lifecycle.md § Runtime root](worker-lease-lifecycle.md#8-runtime-root)).
Tests that reach enrollment select a private runtime root, never the operator's.

The enrollment lock uses `pathutil.OpenOrCreateRootFile` to open existing files,
create missing files exclusively and reopen a competing creator's file once,
avoiding the measured macOS new-name create race before enrollment effects.
Creation retains the lock inode and leaves enrollment ordering and owner-store
authority with their existing owners.

Placing it at the runtime root, not under a fixed `$HOME/.weft/runtime`, was an
operator decision (KB bbb19bd3): runtime state must stay relocatable, and a fake
`HOME` is not an acceptable isolation workaround because it moves credentials. A
consequence is one index per runtime root: a coordinator sees only processes that
share its runtime root. Owner-store fences, not the journal, are what protect a
store from a process under another runtime root.

For a sandboxed Codex lane, follow the
[manual and managed launch rules](../maintainer-guide.md#sandboxed-codex-lane-brief).
A temporary runtime requires excluding implicit temporary write grants so
that journal access cannot expose sibling state.

## Cohorts and intents

- **Cohort:** one record per weft process (CLI command, daemon, worker,
  scheduler, MCP server, ad hoc run). It names the roots and sources the process
  is interested in, and whether it has finished. Nested lifetimes in one process
  join the process's live cohort; a closed or finished cohort is never joined,
  so the next lifetime enrolls a new record.
- **Interest:** a root plus any owner-certified source identities. An interest
  with no certified sources is *unclassified*, and any live intent refuses it,
  even for an apparently unrelated root.
- **Intent:** an immutable, whole-plan exclusion published by a maintenance
  coordinator. While it is live, new starts on overlapping interests refuse.
  Removing an intent is deliberately not part of the startup API.

## Ordering rules

- **Enroll before creating anything.** Every runnable command enrolls before its
  first creating effect. The CLI enrolls before the pre-parse App bootstrap,
  because that bootstrap already starts plugins (`internal/cli/root.go`). Tests
  walk the generated command tree to prove this for every command.
- **Read-only allowlisted commands do not enroll.** `internal/cli/readonly_commands.go`
  owns the closed allowlist of commands that create nothing and therefore skip
  both enrollment points: `weft docs list`, `weft docs get`, and the state-free
  `weft mcp --docs-only` server. Their plugin-doc discovery is read-only and
  never materializes the bundled cache, so they run under a sandbox that denies
  the runtime directory. A new allowlist entry is admitted only with the no-state
  guard test (`TestReadOnlyCommandsCreateNoState`), which runs the command with a
  fresh HOME, WEFT_HOME, WEFT_RUNTIME_DIR and WEFT_ADHOC_AUTHORITY_ROOT and
  requires them to stay empty. `weft mcp` without `--docs-only` boots the App,
  can create state and still enrolls.
- **Validate before enrolling.** Runtime layout and ad hoc scope are validated
  without side effects first (`internal/cli/runtime_preflight.go`), so a refusal
  leaves no journal state behind.
- **One exit owner.** Ordinary exits go through `internal/cli/command_exit.go`,
  which finishes registered cohorts before the process exits.
- **Bounded teardown is not drain evidence.** Teardown waits at most the CLI
  subprocess wait bound. On expiry the cohort is left unfinished, because an
  elapsed wait proves nothing; the next coordinator must treat that process as
  live.

## What a coordinator may conclude

`IntentLock.CheckQuiescent` is a **denial predicate, not a certificate**. It
refuses on an incomplete or unknown process census, on any process whose drain
is unproven, on a changed or unpublished plan, on any unclassified live cohort,
and on any unfinished cohort overlapping the intent. An empty registry proves
nothing: the coordinator must obtain fresh, independent process evidence under
the live intent before installing any owner fence. The process-evidence rules
are in [execproc-cli-primitive.md § process census](execproc-cli-primitive.md#observed-launches-and-the-process-census).
Maintenance keeps a fork-without-exec PID refusal fail-closed; the operator closes the named process before retrying.

## M0 source inventory

The M0 escalation-owner migration fingerprints declarations from the immediate
production Go files in its [input manifest](../../internal/daemon/escalation/testdata/m0-source-inputs.txt).
The [reviewed inventory](../../internal/daemon/escalation/testdata/m0-source-reviewed.json)
records an exclusion or a coverage class and proof revision for each definition.
Classified definitions also carry their full digest in the native or weft-local
provider production coverage table. The full digest binds the canonical
declaration, package name, imports attributed to that declaration and platform
constraints. The body digest isolates the package name and canonical
declaration, so the guard can distinguish a changed definition from a changed
import list. Platform changes are reported separately.

The scanner matches package qualifiers throughout a declaration, including its
signature and types. It retains matching imports in source order, even when a
local name shadows a package. Dot, blank and cgo imports affect the whole file.
An explicit alias supplies the qualifier. Otherwise the scanner uses the
standard library path (dropping a final version suffix), workspace package
clauses or the [third-party name table](../../tools/m0source/imports.go).
For an unknown third-party import, give it an explicit alias or add the verified
name to the table. Run `go test -count=1 ./tools/m0source` to check the table
against dependency sources. The pre-push inventory check uses the table directly.

Run `make lint-m0-source-inventory` before handing back changes to these inputs.
For import-only changes to reviewed exclusions, run
`make refresh-m0-source-inventory`. After reviewing body changes and confirming
that the existing exclusions still apply, use
`make refresh-m0-source-inventory M0_ALLOW_BODY=1`. Review the resulting digest
diff. An import can change what an unchanged declaration resolves to.

New and removed definitions and platform changes require a manual inventory
review. Any full-digest change to a classified definition requires a review of
its class and proof. Update the reviewed row and run
`make generate-m0-coverage-tables` to update both production tables.
The check prints candidate digests for these reviews where a definition exists.
The refresh command refuses these cases and leaves the reviewed file intact.

## Cost

Each lifecycle change rewrites and syncs the index, because the index is the
cross-process evidence. A counting test pins the number of index replacements in
a standard MCP session, so a change that adds rewrites is visible in review
rather than discovered as a slower end-to-end suite.
