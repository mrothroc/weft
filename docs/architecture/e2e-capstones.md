# End-to-end capstones: what they prove, and the rules that keep them honest

A capstone is an assembled end-to-end scenario, named `TestXXCapstone` after the
release that introduced it: one assembled host binary, a hermetic temp root, and
one named subtest per behaviour, each asserting at the boundary a user would see
— a database row, an exit code, a structured error envelope — never a log
substring. All of them run inside `make check` by package membership (the
packages are in the serialized `-p 1 -parallel 1` set because the tests boot
real plugin subprocesses).

## When a capstone is warranted

A release does not need its own capstone. Earlier releases each added one, so
the serialized phase grew with every release while many arms re-proved
behaviour their own packages already covered. Every later gate run pays for a
new capstone, so add one only when the behaviour has a boundary nothing cheaper
can reach:

- it is observable only through the shipped binary across real process
  boundaries (plugin subprocesses, or several workers contending for one store);
- its fixtures must be authored independently of the mapping under test, as in
  the custom-workflow case [below](#what-these-catch-that-a-unit-suite-structurally-cannot);
- or it pins a claim that must survive an upgrade, as the planning capstone's
  upgrade arm does with a binary built before claim admission landed.

Otherwise put the check in the package that owns the behaviour, or add a
subtest to an existing e2e test whose fixture already reaches that boundary.
Capstones that guard a distinct product boundary, such as the custom-workflow
vocabulary and the planning upgrade arm, stay.

## Why one binary, and why a positive control

Every subtest runs against the SAME binary so the release is verified as it
ships, not as a set of unit seams. With `WEFT_CAPSTONE_BINARY` unset the test
builds from the tree for AA/AE/AF, uses AH's owned source fixture, or reuses
TestMain's host for AJ/AU (CI does this).
Set the variable to point the capstone at a specific build. The reason the
variable exists is the positive control: the implementer builds the pre-release
merge-base, points the capstone at it, and pastes which subtests FAIL and how.
A subtest that passes on the pre-fix binary proves nothing about its fix. Tie
the control to a revision using the linker stamps
(`-X …/internal/cli.Version` and `-X …/internal/mcp.developmentBuildRevision`,
visible in the build line of `go version -m <binary>`) and `weft --version`,
not `vcs.revision`. Measured on 2026-09-28: `make build` in a detached worktree
at `573a5b09` produced linker `developmentBuildRevision=573a5b09…` and
`--version v0.8.0-378-g573a5b09`, but `vcs.revision=3dcc848a…`; the fix build
reported the same `vcs.revision`. The pinned Go 1.24.4 raw build does not treat a linked
worktree's `.git` file as a repository root: it walks up to the enclosing main
checkout's `.git` directory and stamps that checkout's HEAD. Consequently,
`vcs.revision` cannot distinguish a control from a fix built in those worktrees.
Corrected development make builds omit automatic VCS metadata for linked
worktrees and retain it for ordinary clones. Raw sibling linked builds under
the pin omit it too; newer Go recognizes linked roots. If linker stamps are absent, report that attribution limit explicitly.

A subtest that cannot be exercised end-to-end is written as an honest sentinel
and the PR body says so — release AF's subtest D is the example: no dispatch
surface populates a gate contract for a lease without a workflow, so the legacy
runtime's disposition stays pinned at its unit seam rather than being faked
through a database write.

## What these catch that a unit suite structurally cannot

⭐ The load-bearing property is **not** that these tests are "end-to-end", and not that
they are capstones. It is that **their process vocabulary is authored independently of
the mapping under test.**

Measured in release `checks-that-dont-check` (2026-09-23). A change made dispatch start a
workflow at the task's actual status. Every unit test stayed **green** while the change
broke *every custom-workflow dispatch in the repo*, because task status and process state
are **different namespaces**: task statuses (`todo`, `needs_design`, …) are SDLC
vocabulary owned by the storage plugin, while process states are arbitrary and owned by
the workflow file — the e2e `availability` process declares only `working` and `checked`.
The two coincide *only* for `software-engineering`, whose states were deliberately named
after SDLC statuses, and that coincidence is what made the change look universally
sensible. See ADR 0014.

A unit suite resolves against fixtures whose vocabularies **match by construction**, so it
cannot express the failing case at all — no amount of thoroughness reaches it.

⚠️ Seven tests caught it, of which only **three** were capstones; the other four were
ordinary gate-behaviour e2e tests. So the remedy a reader should draw is *"author the
fixture's vocabulary independently of the thing under test"*, **not** *"add a capstone"*.
Crediting the wrong instrument sends the next reader to the wrong fix.

⇒ When you add a test for a mapping, ask what supplies each side of it. If your fixture
supplies both, the test cannot discover that they disagree.

## Rules learned the hard way

- **Never inject workflow or task state by SQL.** Until release AF the only way
  to get a custom workflow into a worker lease from a test was an `UPDATE
  task_queue SET task_spec=…`, which exercised a path no author could reach.
  Dispatch now resolves the active project workflow through the same loader as
  `weft workflow show` (ADR 0009), so a test writes `.weft/process.yaml` (a
  tier-1 file must declare its gates, e.g. `gates: {llm_review: {}}`) or sets
  the project's `process_name`, and dispatches through the real CLI or MCP
  path. `git grep 'UPDATE task_queue' -- test/e2e` should stay empty.
- **Open a store a live subprocess may hold through `e2eutil.OpenCapstoneDB`**
  (`test/e2e/internal/e2eutil/capstone_db.go`): one connection plus `PRAGMA busy_timeout=5000`, the
  escalation store's own contract. A bare `sql.Open` races the worker's write
  transaction and fails with `SQLITE_BUSY` while the correct count is already
  visible — the flake class release AF removed. A plain WAL `BEGIN IMMEDIATE`
  does not block readers, so the regression harness for the opener uses
  `PRAGMA locking_mode=EXCLUSIVE` to reproduce the lock deterministically.
- **The stock todo→completed path never traverses `design_ready`**, so a stock
  run exercises `verification`, `acceptance_check` and `code_review` but not
  `design_review`; cover that binding by a workflow-definition test and say so.
- **`verification` needs a real `go` on the worker's hermetic PATH** and a
  buildable module in the sandbox; the AF fixtures symlink the toolchain's
  `go` into the temp root and seed a minimal module.
- **`daemon redispatch` used to be refused in an MCP session that started
  before `.weft/daemon.db` existed.** The escalation store is now opened lazily
  and re-asks existence at use time (`internal/daemon/escalation/lazy_store.go`),
  so a session started before the first escalation can redispatch; older
  harnesses still start MCP after it. A redispatch reopens the task under a shared synthetic
  claimant (`daemon:redispatch`, `internal/daemon/daemonproto`), because no
  worker identity exists at redispatch time; the worker that leases the task
  then ADOPTS that claim when it takes the completion lock (`daemon_lock`,
  `TaskService.AdoptRedispatchClaim`), so the writer is the owner on record and
  every ownership-gated write — including the gate-evaluation audit — lands.
  The AF capstone asserts the resumed run's full `gate_evaluation` row count;
  before adoption the count was zero while the run still completed.
- **Mutation-prove the harness itself.** Revert one landed fix in a scratch
  build and show exactly the corresponding subtest fail naming the boundary,
  then restore byte-identically (`cp` + `cmp`) and show it pass. A capstone
  nobody has watched fail is not a proven capstone.

## Related

- [gate-authoring-surfaces.md](gate-authoring-surfaces.md) — the surfaces the
  AE and AF capstones verify, and what remains open
- [daemon-stdio-protocol.md](daemon-stdio-protocol.md) — the workspace contract
  on escalation that subtest E asserts
- [reachability-proof-method.md](reachability-proof-method.md) — why a green
  test is not a reachability proof

## Release AH: freshness and diagnostic boundaries

`TestAHCapstone` reports these nine boundary verdicts individually. Every probe uses
one attributed host; executable copies have identical bytes. CLI assertions pair
process exits with report fields. MCP decoders consume **all** blocks: the selected
admitted docs probes have two (body, freshness), refusals have one structured
object. Body comparisons exclude freshness/PID. TestMain's inherited opt-out is
explicitly cleared for guarded sessions; topic-refresh sessions deliberately opt
out and assert `disabled`. JSON-RPC errors and startup-degraded tools are outside
the decorated-tool-result contract.

| Probe | Boundary | Pre-AH binary control |
|---|---|---|
| Docregions | Docregion coverage findings coexist with independent drift/generator failure; exit 1/2 | Missing independent finding |
| Assets | Fixture assets: absent/empty 3, synced 0, stale/drift 1, invalid invocation 2 | Missing check surface; absence/stale mutants isolate guards |
| Staleness | Stale **before startup**, replacement after startup, missing source; install recipe artifact | Before-start/missing-source discriminate; replacement predates AH |
| Provenance | Project > user > bundled, owner/source/path and separate source/rendered hashes | Missing provenance surface; rank mutant isolates precedence |
| Envelopes | Success, tool error, opt-out, refusal envelope; exact fixture body preserved | Admitted freshness absent |
| Plugin check | Plugin check absent scope 3, unreadable artifact 2, invalid invocation 2; workspace sentinel | Missing command/report |
| Topic refresh | Changed/added/removed bare and qualified topics, preserved mtime/size, manifest fallback | Old catalog/body remains |
| Inventory age | Fixed inventory observation age, explicit added-directory/restart record | Age absent |
| Linked build | Clean linked `make build` is current/source; linker evidence and recipe coupling | No new envelope; stamp-pair mutant isolates the authority |

The AC8 ledger keeps `(surface, exit, discriminator)` together. Assets use
`IN_SYNC/0`, `CHANGES_REQUIRED/1`, invocation failure/2, and
`INDEX_ABSENT|EMPTY_INDEX/3`. Plugin reports use `MATCH/0`, `DIVERGED/1`,
`UNVERIFIABLE/2`, and `PLUGIN_ABSENT|NOT_APPLICABLE/3`. **Plugin MATCH/DIVERGED
remain an honest sentinel**, not assembled-host E2E coverage: workspace module
versions are unavailable/replaced. The sentinel requires module-level reasons,
not merely exit 2. Pin the missing rows with `TestCompareDirections`,
`TestCompareUnknown`, `TestComparePartialEvidence`, and `TestPluginCheckEnvelopes`;
name this limit in the PR body. Exit-token migration for the old shared absence word is in [installed-asset-freshness.md](installed-asset-freshness.md). `TestPluginInventorySnapshotAge` pins the
unreachable unknown-baseline arms. An MCP `unverifiable` refusal is an `IsError`
tool result, not plugin process exit 2; docs inventory `INDETERMINATE` is another
surface. These words and numbers are not globally unique error codes.

Default acquisition runs `testdata/ah/prepare.py`: copies current tracked and
nonignored source (excluding operator `.claude` links), commits a synthetic
snapshot, creates a linked worktree in that **temporary standalone repository**,
and runs the real `make build` once. Trailing-slash entries that Git reports for
nested repositories are logged and skipped: a snapshot commit would record only
an embedded gitlink, not their source contents; any other directory entry fails
loudly as an instrument failure. It copies selected module-cache inputs into
private writable directories and uses a fresh build cache. Synthetic revision
identity is distinct from the input checkout revision; both are recorded.
HOME, bundled cache, XDG, temp, Go cache and binary directories are isolated.
No `make install` or operator asset directory is touched. Only fixture CLI install
seeds managed assets. Each host path is logged with SHA-256, mtime and
`go version -m`. The admitted ten-field freshness envelope does not expose
revision/dirtiness: those are checked through linker attribution and the owned
checkout; refusal objects additionally expose them.

For stale-before-start, AH backdates a copy by 60 seconds, advances the recorded
source root with an empty commit, then starts MCP and requires
`stale/source_revision_mismatch`; it checks mtime against launch and watcher
start. Cleanup restores the owned revision. The replacement arm atomically
replaces a separate copy, changes its mtime, and polls across the real 30-second
TTL. Source-unavailable coverage temporarily renames only the owned checkout.
A supplied binary without safe source ownership fails dependent instrumentation;
unrelated scenarios continue. No external source checkout is mutated.

On a calibrated host the default test measures user plus system CPU for the
test process and its waited children, including acquisition and cleanup, through
`internal/testutil/e2ehost.StartCPUCost`. Linux and Darwin rusage accumulates
descendant CPU when each generation waits; detached or unwaited descendants are
outside this measure. AH waits for its commands and MCP sessions before taking
the final sample. Keep the package serialized: concurrent work in the same test
process or other children it waits for would also count. Unsupported accounting
or a failed sample refuses rather than silently reverting to wall time.

CPU accounting excludes unrelated processes and time waiting for scheduling or
I/O, while additional computation in the fixture, builds, or scenarios consumes
more CPU. It does not bound pure waits or I/O latency; existing bounded
build/start/request/replacement waits and the package timeout retain that role.
Total wall time is still logged. `WEFT_CAPSTONE_BINARY` retains its affordability
exemption for reviewer controls. Do not remove reachable coverage to pass.

The active calibration table in
[`ah_capstone_test.go`](../../test/e2e/capstones/ah_capstone_test.go) owns the
sample CPU, wall time, starting load and source revision for each admitted
hardware class and exact Go compiler. The test applies the calibration margin
to the largest CPU sample and rounds up to a whole CPU second. It refuses a
calibration whose resulting limit would admit twice the smallest sample.
A measured run on an admitted class fails above the limit. It also refuses a
cost at or below half the limit as stale calibration, so doubling any passing
cost exceeds the limit. Use a complete test selection for affordability
evidence.

A new hardware configuration needs reviewed calibration and a doubled-work
replay before admission. Uncalibrated or unidentifiable hosts still run the
verdicts and print `AH AFFORDABILITY SKIPPED` with their observed identity,
compiler and collection instructions in verbose or JSON output. A toolchain
pin change requires fresh evidence for every active class. A stale active
record fails affordability on every admitted host.

From a clean disposable checkout, stage the bundled binary with the repository
toolchain and use normal gate CPU-slot scheduling. Run the full test with
default acquisition and record sequential samples with host and toolchain
identity, start and end load, command and source revision. Keep the raw
transcripts and derived limit on the corresponding task. Sample collection
reports a distinct, intentionally failing result even when the verdicts pass.

```sh
unset WEFT_RUNTIME_DIR WEFT_CAPSTONE_BINARY WEFT_AH_SOURCE_FIXTURE
WEFT_AH_CPU_CALIBRATE=1 sh tools/check-cpu-budget/run \
  python3 tools/check-runtime-isolation/check.py go test -count=1 -p 1 -parallel 1 \
  -run '^TestAHCapstone$' -v ./test/e2e/capstones/
```

Unset the calibration flag for ordinary verification. The meter's selftests
exercise the acceptance boundaries and reject doubled CPU on an admitted
class. A watched replay of the full workload checks the capstone wiring.
The package ledger below records Go wall durations for test-identity planning.

Nothing rebuilds the host on merge. AH does not establish installation execution,
installed-provider currency, authentication, released-module compatibility, live plugin
discovery, complete build-input attestation, or freshness inside the TTL window.

### Reviewer-only positive controls

These are manual review experiments, **not tests run by `make check`**. Run from
the capstone checkout. All scratch checkouts and their Git metadata stay in temp.
Use the pinned compiler and keep `GOTOOLCHAIN=auto`:

```sh
export PATH="$(GOTOOLCHAIN=go1.24.4 go env GOROOT)/bin:$PATH"
export GOTOOLCHAIN=auto
repo=$(pwd)
fixture=$(mktemp -d)
python3 test/e2e/testdata/ah/prepare.py "$repo" "$fixture" 5b8f853d
WEFT_CAPSTONE_BINARY="$fixture/source/weft" WEFT_AH_SOURCE_FIXTURE="$fixture" \
  go test -json -count=1 -p 1 -parallel 1 ./test/e2e/capstones \
  -run '^TestAHCapstone$' > "$fixture/baseline-results.jsonl"
```

Retain the nonzero exit and all nine verdicts, not just an aggregate failure.
The preparation script writes `ownership.json` binding canonical source/common
Git paths, revision and binary digest. Do not hand-edit it to bless an unrelated
binary. This historical revision predates the test-host adapter. Preparation
builds it with the required test-host tag and a private Go overlay that replaces
its native go-keyring import with an unavailable backend. The manifest records
the revision, removed import and replacement file digest under
`native_keychain_neutralization`. The linked source checkout stays clean.
Current-source controls use the tagged Make build without the historical overlay.
A verified binary-only override remains authoritative but cannot authorize source
mutation. Baseline artifact failures concern that fixture's Makefile, separately
from binary-carried evidence. Missing flags can mask detailed semantics; use the
specific mutants below as complementary controls.

For each mutation start with a fresh scratch clone and original-byte backup:

```sh
control=$(mktemp -d)
git clone --no-hardlinks "$repo" "$control/repo"
# Set file, old and new using one row below; shell single quotes keep $ literal.
cp "$control/repo/$file" "$control/original"
python3 - "$control/repo/$file" "$old" "$new" <<'PY'
import hashlib, pathlib, sys
p = pathlib.Path(sys.argv[1]); old, new = sys.argv[2:]
before = p.read_text()
assert before.count(old) == 1, 'control selector is not unique'
after = before.replace(old, new, 1)
assert after != before and after.count(new) >= 1
assert hashlib.sha256(before.encode()).digest() != hashlib.sha256(after.encode()).digest()
p.write_text(after)
print('mutated bytes and marker verified; line-count delta is not evidence')
PY
fixture=$(mktemp -d)
python3 "$repo/test/e2e/testdata/ah/prepare.py" "$control/repo" "$fixture"
WEFT_CAPSTONE_BINARY="$fixture/source/weft" WEFT_AH_SOURCE_FIXTURE="$fixture" \
  go test -count=1 -p 1 -parallel 1 ./test/e2e/capstones -run "$probe" -v
cp "$control/original" "$control/repo/$file"
cmp "$control/original" "$control/repo/$file"
# Reprepare into another empty temp directory and repeat the same probe to pass.
```

Set these exact assignments before the copy/mutate/build block, one control at
a time. Each selector targets executable code, not comments. No expect-zero
scan includes comments, and no scan demands removal of the intentional mtime
predicate.

```sh
# Install convergence (artifact): expected "install convergence" failure.
file=Makefile; old='install: hooks build'; new='install: hooks'
probe='^TestAHCapstone$/03_.*/d_install_recipe'

# Existing replacement branch: expected "rebuilt-after-boot: expected daemon_stale refusal".
file=internal/mcp/stale_binary.go
old='if s.diskMod.Sub(w.startTime) > stalenessTimeTolerance {'
new='if false && s.diskMod.Sub(w.startTime) > stalenessTimeTolerance {'
probe='^TestAHCapstone$/03_.*/b_rebuilt_after_boot'

# Linked-worktree authority: remove BOTH stamps as one contiguous replacement.
file=Makefile
old='-X wefthq.dev/weft/internal/mcp.developmentBuildRevision=$$weft_revision -X wefthq.dev/weft/internal/mcp.developmentBuildModified=$$weft_modified'
new=''
probe='^TestAHCapstone$/09_'

# Asset absence: expected exit/result disagreement, never a green empty fixture.
file=internal/install/asset_status.go
old='result.State = AssetStateIndexAbsent'; new='result.State = AssetStateInSync'
probe='^TestAHCapstone$/02_.*/absent_index'

# Asset stale classification: expected exact STALE finding absent.
file=internal/install/asset_status.go
old='kind = "STALE"'; new='kind = "NEW"'
probe='^TestAHCapstone$/02_.*/stale_managed_source'

# Source rank: expected project owner/source/rank disagreement.
file=internal/mcp/docs/rank.go
old='return a.source.Rank > b.source.Rank'; new='return a.source.Rank < b.source.Rank'
probe='^TestAHCapstone$/04_.*/project_over_user_over_bundled'

# Inventory age: expected "inventory snapshot age missing".
file=internal/mcp/docs_tool.go
old='if !status.InventorySnapshotAt.IsZero() {'
new='if false && !status.InventorySnapshotAt.IsZero() {'
probe='^TestAHCapstone$/08_'
```

A stamp-removal control must also inspect `go version -m`: if a different
compiler supplies native VCS stamps and still admits the host, report that
behavioral control as non-discriminating; the recipe assertion alone is not
proof of runtime refusal. The pinned Go 1.24.4 is essential to this experiment.

For the two sentinel controls, use the same backup/mutate/restore mechanism,
but run the named unit command **in the scratch clone**, without preparing a
substitute host. They do not certify assembled-host version skew:

```sh
file=internal/cli/plugincheck/compare.go
old='switch semver.Compare(hm.Version, pm.Version) {'; new='switch 0 {'
# This leaves semver used elsewhere. Expected: "comparison envelope" mismatch.
(cd "$control/repo" && go test -count=1 ./internal/cli/plugincheck -run '^TestCompareDirections$')

file=internal/cli/plugin_check.go
old='r.ExitCode = 1'; new='r.ExitCode = 0'
# Expected: envelope DIVERGED/1 versus observed 0.
(cd "$control/repo" && go test -count=1 ./internal/cli -run '^TestPluginCheckEnvelopes$')
```

Normal seam validation (no installation fixture is invoked):

```sh
go test -count=1 ./internal/cli/plugincheck -run '^(TestCompareDirections|TestCompareUnknown|TestComparePartialEvidence)$'
go test -count=1 ./internal/cli -run '^(TestPluginCheckEnvelopes|TestAssetStatusExitMapping)$'
go test -count=1 -p 1 -parallel 1 ./internal/app -run '^TestPluginInventorySnapshotAge$'
```

## AU: observable changes and explicit limits

`TestAUCapstone` separates changes to public behavior from changes that only
strengthen a unit guard. It drives list envelopes and stderr, sparse configuration
and legacy-pin diagnostics, terminal-event notification commands, freshness
responses, and design-review scoring through one selected host and its embedded
local plugin. Each scenario initializes its own project before provider calls,
uses private homes and plugin caches, and verifies local routing. Notifier
commands are replaced with checked PATH shims; their recorded arguments are the
artifact, not an actual desktop banner or an internal diagnostic log.

The pre-release run is interpreted per boundary. Designs filtering and freshness
vocabulary already existed, so their passing control results establish no AU
runtime repair. Parser warnings that remain internal, migration/test-fixture
guards, unavailable review inputs, and unfinished work are named skipped
sentinels with the unit seams that actually pin them. The history fixture proves
paging and the reported limit clamp only over publicly constructible history;
it does not synthesize historical rows with SQL. The no-hit review fixture uses
independent scoring arithmetic, while arbitrary equivalence to a pipeline with
Security removed remains a unit claim. The init fixture reaches the public
add-executor writer shared with interactive setup, without claiming TTY coverage.

Attribution records the executable hash, version, and Go build information.
Revision attribution follows the [positive-control guidance above](#why-one-binary-and-why-a-positive-control).
The shared test-build fallback is explicitly reported as lacking linker attribution. Freshness cases alter only
byte-identical private copies of the selected executable. A scratch mutation of
the table truncation notice must compile, fail at that exact stderr boundary,
and pass after byte-identical restoration. These lane results supplement the
coordinator's gate run on the exact integrated tree.

## BA: workspace scope through the assembled binary

`TestBACapstone` reuses TestMain's binary unless `WEFT_CAPSTONE_BINARY` selects
an absolute override, following AJ/AU. Every subprocess uses that same binary.
The fixture asserts a single storage provider: bundled `weft-local`. Three
projects and a legacy project-less row of each entity type share one explicit
`--db` across the checkout, its linked worktree, and isolated extra directories.
Tasks link to explicitly seeded journeys, avoiding automatic backlog fixtures.
Only legacy ownership is injected with SQL; workflow and queue state are not.

Six lists and both decision search surfaces assert exact IDs and scope echoes
for the main checkout, linked worktree, two-project union, all-projects override,
and explicit project precedence. Empty workspaces and unbound directories must
return the structured refusal. The unassigned report checks all six entity
counts and IDs, then compares checkpointed store bytes before and after normal
and dry-run invocations.

The pre-BA control fails workspace setup (local workspace entities were absent),
workspace/refusal assertions, override flags, scope echoes, and the report action.
The provider subtest passes and is explicitly **non-discriminating**. Independent
read probes continue after setup failures; those failures establish a missing
integrated feature, not isolated proof of every resolver branch. Linker stamps
attribute the control; native `vcs.revision` does not. The recorded workload uses
the uncached terminal event and machine-load metadata described below.

## AS: dispatch and worker refusals through the assembled binary

`TestASCapstone` follows AJ/AU/BA: it reuses TestMain's binary unless
`WEFT_CAPSTONE_BINARY` points at an absolute override, every subprocess runs on
that one binary, and the control build is attributed by linker stamps rather
than `vcs.revision`, which pinned raw builds in nested linked worktrees can
misattribute to the enclosing checkout. The arms exist because a refusal that reads as success is only visible
at the boundary: a task that continues, a queue row that stays pending, or a
run that completes when it should have stopped.

The fixture vocabulary is authored independently of the mapping under test where
that matters. The progress and redispatch arms write their own tier-1 workflows
rather than reusing the shipped one, so the only thing that can fail a run is
the acknowledgment itself. The unavailable case injects its fault as a schema
trigger on the progress table — a storage write failure, not injected task or
queue state — which is what keeps it distinct from the refused case: one report
is rejected by policy, the other cannot be recorded at all, and the two are
carried as different classes on the blocked reason. The refused report is a
state acknowledgment rather than a progress report, because the worker path
acknowledges the entered state before it reports progress, so a single ownership
check decides it.

The explicit-workflow arm must run with no project workflow file. With one
present, ADR 0009's earlier name-collision check answers first and the agreement
check under test is never reached, which would prove the wrong mechanism. The
plugin arm shadows the bundled plugin with a project-local copy whose binary is a
stdio proxy: it execs the real plugin unchanged and renames exactly one method
before the real plugin sees it, so the plugin's own unknown-method refusal is
what the run observes. The same proxy in pass-through mode is the non-vacuity
control. No plugin-side receipt can exist for this arm: the receipt is written
inside the handler that ran and decided, and a method the plugin never receives
has no handler to write one.

Against the pre-release control, the provider guard, the collision and
same-name workflow cases, the redispatch start state, the scheduler asymmetry,
and the proxy's pass-through mode all pass, and are labelled
**non-discriminating**; the remaining arms fail there, and the unavailable
progress case shows the original defect directly — the write failed and the task
still completed. The producer/worker arms are observed through the scheduler's Service handoff:
a release-scoped frontier grant produces one durable transfer receipt, a separate
worker runs the fake engine under the stock workflow gates, and one feedback
receipt proves accepted settlement. The paired blocked-engine arm verifies the
selected execution timeout through worker `EXECUTION_TIMEOUT`; both producer and
worker are joined on cleanup. The earlier local gated harness is retired. Its
historical pre-release discrimination describes the old binary, not a claim that
the removed scheduler constructor still executes.
Only one sentinel remains — the cancelled
terminal request, because the stdio protocol carries no cancel frame and an
in-flight task's context is cancelled only by the worker's drain timeout racing
the report — and it names the unit test that pins the fix at its seam. The
scheduler and the worker are both started in their own process groups and
stopped by group: killing only the direct child leaves the plugin and engine
grandchildren alive, and a blocked fake engine whose release file was removed
with the fixture root then never exits.

## Refactor A: the boundary contracts through real subprocesses

`test/e2e/runtime/refactora` is the capstone for the boundary-contracts release. It
is a package of `TestRefactorA_*` tests rather than one `TestXXCapstone`, and each
drives the staged plugin or a real worker at one boundary, asserting the refusal or
outcome a caller would see:

| Test | Boundary | Owning doc |
|---|---|---|
| `BoundaryRefusalsAndLazyStoreRecovery` | malformed `worker_*` requests refused before any store effect; an unopenable store recovers without a restart | [daemon-stdio-protocol.md](daemon-stdio-protocol.md#operation-specific-decoders-at-every-ingress), [boot-and-store-safety.md](boot-and-store-safety.md#weft-local-store-lifecycle-one-opener-one-lazy-handle) |
| `RebindRefusalPreservesHeldBinding` | a re-register that changes a binding dimension under a held lease is refused, and the held binding keeps serving | [worker-lease-lifecycle.md](worker-lease-lifecycle.md#registration-binding) |
| `MalformedLeaseRefusedBeforeEffects` | a worker refuses a partial lease from its daemon plugin before acknowledging or launching an executor | [daemon-stdio-protocol.md](daemon-stdio-protocol.md#operation-specific-decoders-at-every-ingress) |
| `LocalOwnerServesEscalationsWithCloudCredentials` | remote-worker credentials in the environment do not take escalation access from a local daemon owner | [daemon-owner-bindings.md](daemon-owner-bindings.md) |
| `TerminalReportIsExactlyOnce` | one logical terminal outcome for an accepted completion on the worker path | [runner-contract.md](runner-contract.md) |

The lazy-store arm waits for recovery with a bounded await that reports the last
error, not a sleep; the malformed-lease arm uses the `fakecloudworker` fixture's
env-selected malformed mode and records which methods the worker called.

## AO: ad hoc orchestration through one assembled run

`test/e2e/capstones/adhocorch` holds `TestAOCapstone`, the capstone for the ad hoc
orchestration release. It runs one foreground `tasks dispatch --placement adhoc`
against a committed fixture project and asserts only at boundaries a caller can
observe: the typed dispatch lines and their exit codes, rows in the host's own
stores and in the storage owner's, git refs in the fixture repository, and the CLI
and MCP JSON envelopes. The fixture authors its own tier-1 workflow that mirrors
the shipped design corridor instead of loading the product's file, so the status
projections, claim targets and artifact hooks under test are the ones a project
policy derives rather than the ones a bundled default happens to carry. Binary
attribution follows AJ/AU/BA/AS: TestMain's binary unless `WEFT_CAPSTONE_BINARY`
selects an absolute override, and every subprocess of a scenario runs on that one
binary.

Most arms read the same happy-path dispatch, created once at parent scope so the
fixture outlives the subtest that first needed it; a second scenario rebuilds only
the one workflow that has to differ. Sharing the run is what makes the ordering
claims affordable and honest: the design stage's engine invocation, the stored
design and its author, the attestation that a different engine reviewed it, the
implement stage resuming the design session at its own model and effort, the gates
the workflow binds, the lease the host owns, and the retained result branch are all
read from one execution, so no arm can be satisfied by a different run reaching a
different state. Sequencing is read from the run-state store, which carries the
stage visits, the affinity session per stage and the independent-of link, and the
gate roster and its evaluations are read from the rows the plugin persisted after
deciding, not from a report the run printed about itself.

The engines are stubs on the fixture's private PATH: a codex-shaped one and a
pi-shaped one, each installed under its own adapter's name, with every credential
helper shadowed by a failing shim and the cloud API pointed at an unreachable
address. Each records a witness — the argv it received, the prompt as delivered,
the workspace it ran in — because model, effort and session continuity are only
observable at that process boundary, and because the witness is an artifact a
later arm can assert against without re-reading a log. The stubs also honour the
obligations the host really imposes rather than only what the assertions need: the
review engine copies the reference, revision and structural receipt the runner
supplies as review input data. The runner publishes the ignored design and verdict
files through weft-local. The shared dispatch attempts to commit the six force-staged
sections and checks that the repository hook refuses the additions. The author
leaves those files on disk and later commits the implementation. The test compares
each lease commit with its parent so a subsequent deletion cannot hide a new path
under the root `.weft/` directory. Tracked workflow edits remain valid.

A planted gate is what makes `gate_refused` reachable, and it must be a gate with
no callable provider under a fail policy rather than a gate that returns findings:
a declared deterministic gate that does find problems rewinds the work state and
spends the revision budget, so asserting a refusal there would confuse two
different outcomes. The lease arm holds one stage in flight past the renewal
cadence, because the host's ad hoc lifetime and cadence are not configurable from
the outside; a stage that returns sooner cannot distinguish a renewed lease from
an untouched one, and sampling the grant's own expiry while the stage is still
running is the only place the advance is visible. Membership and release are then
read from the grant's own terminal operation row, so the proof is about the lease
and not about a summary the run chose to emit.

One arm withholds a capability instead of exercising it: a task that starts at
`todo` must reach `completed` under a daemon owner that never declares the
artifact-hook capability, because the artifact preflight covers only the stages the
run must reach and this corridor holds no stage that produces artifacts. Withholding
it at the boundary is what keeps the arm honest — plugin precedence lets the fixture
install a project-local copy of the bundled plugin whose manifest omits that one
declaration, the arm asserts the host selected that copy as the provider of every
component it owns, and the run selects the bundled lifecycle by process name from a
project that ships no workflow file, so neither the capability nor the workflow comes
from a fixture seam. `mode="workflow"` is asserted before any state, because a
dispatch that resolves no workflow still succeeds and still delivers a result, and
without that assertion the arm would pass on a run that never assembled one. Against
a host built before the fix only this arm fails, refused at preflight with
`ARTIFACT_HOOK_UNAVAILABLE` before any engine runs, which is exactly the difference
between a requirement scoped to reachable stages and one applied to every state the
definition declares.

The package groups the orchestration cases that run real build verification.
Against a host built before the release, every arm fails on a release
surface, and the failures name those surfaces: the engine argv carries no
per-stage model or effort and the design stage is reported out of order because no
artifact hook stored the design, the run-state store does not exist, the gate
roster is empty, `--stage-range` is an unknown flag, and an oversized listing
crashes the plugin on the frame instead of answering it. Those are the release's
own boundaries failing, which is what the control exists to show; see the
[positive-control guidance above](#why-one-binary-and-why-a-positive-control).

## Unified dispatch: one workflow through every placement

`test/e2e/capstones/unifieddispatch` holds `TestUnifiedDispatchCapstone`, the
capstone for the release that made the daemon scheduler submit through the same
dispatch service as pool and ad hoc. It runs the same workflow three ways (pool,
scheduler-origin and ad hoc) through the selected shipped binary, so a claim that
"every placement runs the workflow" is checked against three real runs rather than
one run and two assumptions. Composed in-process runs of the same placements carry
the claims that only an in-process boundary can observe: one terminal report per
lease, read at the terminal envelope and the task source's complete call, and the
order of the run's required events in a full capture.

Its failure paths use hard kills rather than cooperative stops, because a killed
worker cannot report its own lease loss. A killed pool worker is observed from the
survivor's side as a fenced expiry with no further writes. A killed scheduler worker
whose engine drain is unproven is held, not re-dispatched: the subtest lists the
hold, selects it by hold id and revision only, shows that a due reconcile pass leaves
it alone and that a stale revision is refused, releases it with the audited
`weft worker release-hold`, and then sees the same queue row acquired exactly once
([worker-lease-lifecycle.md § Audited process-hold release](worker-lease-lifecycle.md#audited-process-hold-release)).

The wedged-engine subtest is deliberately bounded to what it can observe. A
TERM-resistant engine is gone after the execution timeout, with one typed timeout
report and retained evidence, but disappearance cannot show *which* mechanism killed
it: the standard library's wait-delay kill and execproc's per-PID cleanup of owned
descendants also remove the engine when the termination helper's KILL phase is
skipped. A mutation that skipped only that phase stayed green here, so the TERM,
grace, KILL ordering is proved by the `core/execproc` termination unit tests that
the subtest's comment names, and this subtest's mutation disables termination
altogether. See [mutation-proof-method.md](mutation-proof-method.md#ways-a-green-lies)
and [execproc-cli-primitive.md § Engine termination](execproc-cli-primitive.md#engine-termination-and-census-proof).

## Worker hardening: concurrent workers on one store

`test/e2e/capstones/workerhardening` holds `TestWorkerHardeningCapstone`, the
capstone for the worker hardening release. Its claims are about concurrency, so
every arm runs several real worker processes against one weft-local store file.
Each arm drives real SQLite writer contention through its fix's own barriers and
clocks. Ordinary heartbeat and renewal work is phased across the same 250 ms
interval. Readiness receipts pace fresh starts where the claim begins after
startup. The parent builds the host, provider and companion binaries once with
`-race` from an immutable source snapshot, and every arm runs those artifacts.

The fixture coalesces liveness writes to at most one per worker per second to
reduce writer contention with renewals. Liveness and renewal each made up
about 40% of traced writes
(`20261130T081907-60247-pl-1157-trace2-1`, `20261130T081908-60314-pl-1157-trace2-2`).

It runs in `make check-full` and, in the default `make check`, only when one of
the packages it exercises changes. `tools/check-selection/suites.json` lists
those packages: the capstone, each package it builds a companion binary from,
and every repository package their worker-hardening files import directly.
`TestWorkerHardeningTriggerMatchesImports` fails when an import or companion
changes without the list. A change only to a nested package, or to code the
capstone reaches only transitively, leaves it to the deploy gate.

The base arms carry the properties every later arm depends on. A worker never
leases a row whose required engine it lacks. A failure injected after a grant
releases that lease, fenced by token and generation, so each row completes
exactly once. No store error escapes as an internal error. Long-running leases
keep renewing while the other workers contend for the writer, and no renewal
misses its confirmed deadline. Under sustained write demand above the writer's
capacity, unfair SQLite busy polling can still let a lease expire. Lane VM
traces measured about 13 commits/s served against up to 64 write attempts/s
offered (`20261130T063517-904-pl-1157-tx1` and `20261130T063518-987-pl-1157-tx2`).

The fixture lease is derived from the store's writer bound, not tuned.
`fixturephase.LeaseTTL` is two store-writer waits, plus one renewal cadence,
plus the worker's renewal margin. A store-writer wait is the weft-local SQLite
`busy_timeout`, pinned to the store's pragma by
`TestStoreWriterWaitMatchesBusyTimeout`. A renewal re-anchors expiry only once
it holds the writer, and the worker measures its deadline from the request's
start, so a lease survives as long as each renewal gets the writer within
`busy_timeout`: one renewal may wait that long, and so may the next, one cadence
later. Every real-clock window the capstone checks (acknowledged validity,
multi-lease evidence, the forced writer hold) derives from the same constant,
and so does the execution timeout of the shared scenario tasks: the renewal
window plus the one-minute work budget those tasks had when the window was
12 s (`TestWorkerHardeningRecoveryTimeoutCoversLeaseWindow`).
Production leases last minutes, so the bound matters only to the fixture.

The fixed 4 s lease this replaced assumed a quiet host. On the three-CPU Linux
gate host RenewLease reached a p99 of about 1 s and a maximum of 2.9 to 4.1 s,
and C's workers lost their leases before the cohort barrier
(`20261203T052227-19941-ds-108-base`, `20261203T052227-19953-ds-108-parent`,
`20261203T052227-19971-ds-108-deploy`). The liveness-pulse window is sized for
writer load, not for the lease, and stays at one second.

Gate rule: when a deploy gate fails only in `TestWorkerHardeningCapstone`, and
the only failure is C's pre-barrier signature, `result worker N returned before
cohort barrier: … lease lost: expired`, re-run the capstone package once,
exclusive, at the same commit. A pass there clears the gate. Any other failure,
or a second failure, is red.
The renewal arm runs on an injected clock, which places every deadline exactly.
A real-clock variant proved the same property, timed against the host's speed.
The recovery arm's renewal load still runs on the real clock.

Each lettered arm proves one fix under that contention:

- **A, start:** a pre-launch failure with proven NotStarted is settled exactly
  once through the ordinary fail path, keeps its typed reason, and is never
  retried as a transient engine failure.
- **B, recovery:** a drain hold that survived a restart is cleared exactly once
  when a recovery census races the audited release-hold command. It runs with
  each side winning the race.
- **C, result:** a latched workspace recording failure is reconciled before the
  result is ready while other workers keep renewing, for both the workflow runner
  and the flat runner.
- **D, outcome:** a confirmed outcome is never overwritten by a lease loss, with
  the loss arriving both before and after confirmation.
- **G, capacity:** under worker churn, every capacity slot ends either released
  or listed as held with its evidence; none is stranded silently.

The concurrent arms also run in a native linux/arm64 container, because the
self-hosted fleet targets Linux as well; `ContainerInput` checks that container's
recipe and inputs before any arm starts.

Arm G found three contention defects that a serialized test cannot reach. The
pool orders queue rows by a creation time with whole-second resolution and breaks
ties randomly, so the fixture queues its second wave in a later second rather than
relying on enqueue order. A fresh grant's first renewal waited behind its peers'
acquisitions on the one writer, and it now gets the grant's validity
([worker-lease-lifecycle.md](worker-lease-lifecycle.md)). A registration that ran
out of its admission budget was refused as an internal error and ended the worker;
the provider now answers it as busy, and the worker retries a busy first
registration. The green runs before those fixes were all under `-race` on a loaded
host, which slowed the waves enough to hide the first defect. Run the arm without
`-race` as well, and concurrently, when changing anything on that path.

**Positive control.** The capstone selects its controls through the
`hardeningMutation` constant, which is set only in a disposable copy of the test
source; the checked-out production code is never edited. A named mutation patches
the snapshot before the binaries are built: for example, dropping the trusted
start cause, letting a late loss overwrite a confirmed outcome, or hiding a held
slot from the listing. Each one must turn its arm red at the arm's own assertion.
Empty selects the unmodified snapshot.

The release's other planned arms moved out of this capstone. The escalation arm,
and the half of arm A in which a permanent admission refusal is settled once by
the provider, need provider-owned escalation settlement that has not landed yet,
so both moved to a later release's task. The collector capture-budget arm moved
to the task that fixes that budget.

## Planning: release admission through the assembled binary

`test/e2e/capstones/planning` holds `TestPLCapstone`, the capstone for the planning
release. Its lifecycle arm drives one project through the shipped CLI: plan review
reports WSJF-order and oversize advisories, a planned release refuses claims and a
running one admits them, adding a task to a running release needs the approval
pair, and completion needs the checked work entry. A second arm builds a binary
from the commit before claim admission landed, makes a claim with it, and
completes that claim with the binary under test, so an upgrade must honour claims
the old rules allowed. A third arm reads the installed skills for the anchors that
teach these rules. Each arm was watched failing, for its own reason, against a tree
without the behaviour it pins.

Its separate package groups release admission cases with their local helpers.
Its CLI fixture, subprocess runner and envelope assertions are shared through
`test/e2e/internal/e2eutil`.

## Package partition

Most capstones and their local helpers live in `test/e2e/capstones/`.
The Refactor capstone packages are under `test/e2e/runtime/`.
Root `test/e2e` holds the database-helper regressions.
CLI command tests are in `cli/`. The designs, quests and tasks lifecycle CLI
tests are in `cli_lifecycle/`. MCP tests are in `mcp/`. Worker, gate, notifier,
daemon and other runtime tests are in `runtime/`. Files retain their old
basenames, so these categories also resolve older flat-layout documentation
links. Shared cross-package helpers, including the former main_test.go lifecycle,
are now non-test files in `test/e2e/internal/e2eutil/`. Local capstone helpers stay
with their consumers. `testdata/` stays at the e2e root and references from child
packages are anchored at the repository root.

Isolation rules, AE's handwritten inventory pin and the two known intermittent
runtime tests are in [e2e-harness.md](e2e-harness.md). Keep those contracts when
adding or moving tests. No explicit child entries belong in `TIMING_SENSITIVE_PKGS`:
`./test/e2e/...` and `/test/e2e($|/)` cover the whole tree. Each package delegates
TestMain to `e2eutil.RunTests`; list-only discovery skips host/cache setup.

The ordinary Make recipes run timing-sensitive packages with
`-count=1 -p=1 -parallel=1` and `SERIAL_TEST_TIMEOUT` (15m by default).
Go discovers tests in each selected package and reports elapsed time
and failures. The timeout covers the test binary's test timer. Compilation
and work in TestMain before the timer starts contribute additional wall time.
