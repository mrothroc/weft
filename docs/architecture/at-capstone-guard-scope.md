# AT capstone: guard scope and guard messages

AT fixed a family of guards whose **scope or success message was narrower than
what it claimed**: a check that read a hand-copied list and drifted from its
sibling, a message that named no denominator, a message that implied a runnable
artifact where only a committed placeholder existed, and a lock whose descriptor
outlived the run. This document records, for each fixed guard, what it now states
or checks, how the capstone observed the claim, and **what the observation still
does not establish**. That "does not establish" clause is the durable part: a green guard is
evidence about its own input, not about the world beyond it.

This is reasoning about the integrated tree, not a transcript. Counts, timings,
load averages, revisions and exit codes are deliberately absent: they drift, and
the commands below reproduce them. The
[scope inventory](guard-scope-inventory.md) enumerates which hand-maintained
scope lists were audited and which were accepted or filed; the
[proof inventory](guard-proof-inventory.md) tiers what each selftest actually
drives. Neither is exhaustive.

## The guards

**Toolchain pre-flight** (`check-build-toolchain`, invoked by `check` before the
lock and as `check-impl`'s first prerequisite). States the Go that will build the
binaries and the pin resolved from the workspace, and refuses when they differ.
Observed by putting an ambient Go first on `PATH` and watching the refusal name
both versions; the positive control is the same make target on a primed shell.
Does **not** establish the linter's own pin, nor CI's toolchain, and the
goal-scoped ordering deliberately gives standalone selftest targets no pre-flight.

**`doc-regions verify --paranoid`** (`verify-doc-regions`). Runs every registered
generator twice and rejects byte-level nondeterminism, and refuses a registry that
declares no generator. Observed by repointing an existing region at a generator
that emits the expected bytes once and something else the second time; the
transition gate keeps its single pass by design. Does **not** establish
determinism across environments — different locales, path lengths, CPU counts or
Go versions can reorder a map-driven region.

**`make lint`'s module list** (shared `go-work-modules` enumerator). Derives the
modules from the workspace's `use` block instead of a hand-copied list, and
refuses an empty enumeration. Observed by planting a workspace module and watching
lint attempt it. Does **not** establish a green lint: whole-tree findings debt is
tracked separately, and the judgment is *no new findings*, not *zero findings*.

**`verify-generated` and `verify-bundled-package` messages**. Each now states the
denominator it actually applied (registered paths, and the manifest plus a
non-empty staged-binary entry) and says plainly that the runnable binary is not
established. Observed by overriding the registered-path list so the stated count
follows it, and by mutating a copy of the inventory to drop the entry and
watching the refusal. Does **not** establish that the registered-path list is
complete (a filed follow-up owns dynamic discovery), nor that a runnable binary
exists — the real binary is gitignored and staged by the build/test prerequisite.

**Guard-scope sweep's derived scopes**. The host-purity import pair now reads one
shared directory list, and the skill-topic guard derives its scan roots by glob;
each refuses an empty or unresolvable scope. The docs-vocabulary roots stay a
stated policy list (they are the authority) and now refuse when a root is missing. Observed by planting a
directory or plugin whose content violates the guard and confirming the derived
scope reaches it, and by emptying the scope and confirming a refusal that names
the cause. Does **not** establish that a directory missing from the shared list is
covered — that projection is a filed design question — nor that a scope
*predicate* is neither too narrow nor too broad; only the enumerated scope was
audited.

**`check-lock`**. Runs `make check`'s serialization through the lock helper with
the descriptor released for the child, so a detached descendant cannot hold the
machine-wide lock after the run. Observed by starting a detached survivor through
the helper and confirming the lock is immediately free, and by holding a lock and
confirming the waiting message names the holder. Does **not** establish that no
other code path opens the lock, nor anything about lock ordering under
concurrent runs.

**E2E daemon watchdog**. A harness-owned process watches a parent-death pipe and,
when a test binary dies on a timeout panic, reaps each recorded daemon group and
every group that escaped it. Observed by forcing a timeout in a spawner that
leaves both a recorded daemon and a grandchild in a fresh group, and confirming
both are gone; a normally-stopped group is unrecorded so a recycled pgid is never
signalled. Does **not** establish reaping for a group no code recorded, nor
protection when the watchdog process itself is killed.

**`lint-sql-offset` per-site markers**. Authorizes an offset literal by an
explicit per-site marker rather than a whole-file waiver. Observed by planting a
SQL offset literal and confirming the refusal names it, and by confirming the same
word in prose passes. Does **not** establish that every offset-shaped literal in
the tree was judged: lowercase SQL with no bind and no keyword is a documented
residual.

**Module self-containment**. Builds and vets each workspace module with the
workspace switched off, so an import satisfied only by a sibling module is caught.
Observed by extracting `core` outside the repository and running its tests with the
workspace off. Does **not** establish test-level self-containment for the other
modules: the guard itself is build plus vet, and only `core` was test-run alone.

**Host-purity import guard's module path**. Derives the module path from the root
module file and refuses when it cannot be read, so a planted host import of a
plugin-domain package is flagged under the current path. Observed by planting such
an import and by pointing a fixture at a module file with no module line. Does
**not** establish boundaries beyond imports, nor coverage of host directories
absent from the shared list.

**Local-worker startup timeout**. The boot-timeout path formats a diagnostic
safely while a child is still writing to stderr. Observed by running the boot test
under the race detector and requiring the child's stderr in the diagnostic. Does
**not** establish race-freedom elsewhere in the harness, nor that every timeout
path is exercised.

**Canary staging**. The canary target stages the bundled package before it runs.
Observed by reading the target's prerequisite and by running it. Does **not**
establish the bundled artifact's correctness — only that it is staged before use.

**`source_root_unknown` remedy**. The freshness refusal's wire text names a real,
non-empty recovery action, pinned by a frozen-values test. Observed by running the
remedy test and the frozen-wire-values test. Does **not** establish that every
other refusal states an actionable remedy.

## Re-running

- Pre-flight: `make check-build-toolchain` and its selftest; `make -n check` shows
  the pre-flight ahead of the lock.
- Doc regions: `make verify-doc-regions` and `make verify-doc-regions-selftest`.
- Modules and lint: `make check-modules`, `make go-work-modules-selftest`,
  `make lint` (read as *no new findings*).
- Generated/bundled scope: `make verify-generated`, `make verify-generated-selftest`,
  `make verify-bundled-package`, `make verify-bundled-package-selftest`.
- Guard scopes: `make lint-core-purity`, `make lint-core-purity-host-test-selftest`,
  `make lint-skill-topics`, `make lint-docs-vocab`, `make lint-pending-purity`,
  and the tests in the lint tool packages named in the
  [scope inventory](guard-scope-inventory.md).
- Lock: `make check-lock-selftest`.
- Watchdog: the e2e daemon-timeout reap test and `make test-e2e`.
- Sibling guards: `make lint-sql-offset` and its selftest,
  `make verify-module-selfcontained` and its selftest, `make canary`.
- Local-worker boot timeout: `go test -race -run TestWaitForWorkerBoot ./test/e2e/internal/e2eutil/`.
- `source_root_unknown` remedy: `go test -run TestStalenessRemedy_SourceRootUnknownNamesActionableRecovery ./internal/mcp/`
  and `go test -run TestWireValuesAreFrozen ./internal/freshness/`.

`make check` remains the gate; the individual targets above isolate one claim at a
time. [ADR 0017](../adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md)
is the governing warning: a guard whose advertised reach exceeds its actual reach
suppresses the fix for its own gaps, so this document states the reach.
