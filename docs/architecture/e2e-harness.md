# The e2e harness: layout, isolation and observation traps

How `test/e2e` is laid out, how a test selects and isolates the binary it runs,
how to observe a worker subprocess without fooling yourself, and the known
intermittent tests. Why capstones exist and what they prove is in
[e2e-capstones.md](e2e-capstones.md), along with the [package layout](e2e-capstones.md#package-partition).

## Layout

The packages are the root harness contracts, `capstones/`, `cli/`,
`cli_lifecycle/`, `mcp/` and `runtime/`. Shared helpers are importable non-test
code in `test/e2e/internal/e2eutil/`; each package's TestMain delegates to
`e2eutil.RunTests`. `go test -list . ./test/e2e/...` discovers the tests without
building hosts. List capstones with `find test/e2e -name '*capstone_test.go'`.
All packages stay under the serialized `./test/e2e/...` glob and run inside
`make check`.

`testdata/` stays at the e2e root. Moved tests use repository-root paths, never
paths relative to a child package's working directory. `make test`, `test-v`,
`test-race` and `test-cover` keep other packages parallel and serialize the
timing-sensitive set. The serial runner uses `SERIAL_TEST_TIMEOUT` (15m by
default). Ordinary recipes use `GO_TEST_TIMEOUT` (10m).

For a targeted `tools/e2e-test run` invocation, repeat `-exclude-package` for
each exact Go import path to omit from the resolved package selection. The
runner refuses unmatched exclusions and an empty result. Use Go's `-skip` to
filter individual tests.

AJ’s source census recurses through helper and child files, excludes fixture
source under `testdata`, and keeps a nonempty bidirectional inventory of bare SQL sites.

## The binary a test runs

**Build or verify what you execute.** For a selection containing e2e packages, the
serialized runner builds one tagged host into an invocation-private temporary directory. Each E2E TestMain verifies the
`WEFT_E2E_HOST_MANIFEST` handoff against its checkout and the binary's SHA-256
before setting `e2eutil.BinaryPath`. The artifact is read-only and retained until
all selected packages exit; the runner then removes it, including after test
failures. It is never a persistent cache or shared across check invocations.
An invalid supplied manifest refuses rather than silently rebuilding.

Direct `go test` without that handoff builds a package-private host and cleans
it after the package exits. Listing tests skips host acquisition in both cases.
The shared, fallback and specialty builds use `e2ehost`, which requires the
`weft_test_host` build tag and verifies that the artifact excludes the native
go-keyring dependency. `WEFT_CAPSTONE_BINARY` must be absolute and pass the same
artifact verification. Race and coverage options still apply to test binaries.
Each package keeps its own bundled cache, watchdog, databases and runtime fixtures.
The source guard checks the measured build routes through `e2ehost` or
`cliartifact`, including the AH and shell smoke entries.

The shared runner's worker setup disables the OS worker keychain and exports a
random package scope. `BuildTestEnv` and the minimal CLI environment transfer those
settings through `runtimeenv.WorkerEnv`. Use the same helper for scratch worker
environments. Stable registration uses `weft-test-worker-<scope>`, and local runs
use `worker-test-<scope>-<suffix>`. A tagged process launched without a scope
generates a private scope for that process, and its detached child keeps the
identity assigned by the launcher.

Never execute the repository-root `./weft`: its
age is whatever the last `make build` in that checkout left, and a gate once failed
because a test ran a days-old copy of it. The same rule applies outside `test/e2e`:
the `docs_current` self-hosting test in `plugins/weft-local/pluginserver` builds
its own host for that reason. Tests that execute the staged bundled plugin still
trust `make build`'s staging; that is a known open gap.

**Binary selection.** AA, AE and AF build a private binary when
`WEFT_CAPSTONE_BINARY` is unset; AH owns its source fixture and acquisition; AJ and
AU reuse TestMain's binary. An absolute override propagates to every capstone
subprocess. Keep `WEFT_CAPSTONE_LOCAL_BINARY` for AA, and AH's
`WEFT_AH_SOURCE_FIXTURE` ownership validation and acquisition-inclusive deadline.
AH carries the caller's `GOMAXPROCS` into its isolated build and runtime fixtures;
its build flags and mutable caches remain private.

**The positive control is part of the deliverable.** Build a tagged, verified
test host from the pre-release merge-base, point `WEFT_CAPSTONE_BINARY` at it,
and report which subtests fail. For revisions that predate the tag, use a
disposable native-free overlay with recorded provenance. See the
[historical AH control](e2e-capstones.md#reviewer-only-positive-controls).
Verification of such a historical host attests only that it links no native
keychain code. Its source predates test-scoped worker ids, so it would derive
the host's production worker id: never run worker commands on it. A
subtest that passes on the control is labelled non-discriminating, not dressed up.
Attribute the control by `weft --version` and the linker stamps, never by
`vcs.revision`: [host-binary-staleness.md](host-binary-staleness.md) explains
which builds carry native VCS metadata and why linked-worktree development builds
omit it. Build the control from a detached worktree or `git archive`, never by
checking out a revision in your working tree.

**Tests need the staged bundled binary** (`make build`). A clean checkout with only
the placeholder boots with the core tools and no SDLC provider, and many tests
fail spuriously.

**The local worker runs the staged plugin, not your source.** `e2eutil`'s
`TestMain` builds only `./cmd/weft`; the worker that executes tasks runs inside the
staged `bin/weft-local`. A mutation to `core/executor` or `core/worker` code on the
worker path therefore never reaches an e2e test until `make build` restages it. A
mutation proof on that path is: mutate, `make build`, run (expect red), restore,
`make build`, run (expect green), and record the staged binary's sha256 at each
step. Without the rebuild the mutated run passes, and the arm looks as if it
"survived" when the mutation was never executed. Measured: a restored
Fail-then-Escalate mutation passed an e2e test until it was rebuilt, then failed it.

**A test runtime directory must be mode 0700.** weft refuses any other mode for
`WEFT_RUNTIME_DIR` ([daemon-config.md](daemon-config.md)), and an MCP e2e test whose
runtime directory is 0755 fails with a bare "read response: EOF". Create it with
`chmod 0700` outside `~/.weft`.

**Run under the pinned toolchain.** The `go.work` toolchain directive is the pin.
An ambient newer Go builds binaries that the capstones refuse to attribute
(`instrument failure: binary_toolchain_mismatch`, seen first in `TestAHCapstone`);
that is the recipe not applied, not a flake and not a pass. Recipe:
[CONTRIBUTING.md § Local toolchain and linter recipe](../../CONTRIBUTING.md#local-toolchain-and-linter-recipe).

## Isolation

- **Isolate every weft-local invocation in a temp project with its own `.weft/`.**
  weft walks up from the working directory to the nearest `.weft/`, so an isolated
  `HOME` alone can still write a shared store. Workers also get a `HOME` separate
  from the project root.
- **Every e2e test process runs under a private `HOME`.** An e2e package's
  `TestMain` must call `e2eutil.RunTests`, which runs the test process under
  `runtimeenv.Run`: the process and every child it starts get a private `HOME`,
  `WEFT_HOME` and bundled-plugin cache, however they launch weft.
  `TestRunnerIsolatesTestProcessHome` checks this for the root `test/e2e`
  package; nothing checks that a new package calls `RunTests`.
  `lint-home-resolution` bans home lookups that bypass `$HOME`.
- **A direct `go test` run gets prevention, not detection.** Only a run that
  `tools/check-runtime-isolation` wraps (`make check`, the deploy gates, or
  `run-isolated`) also fails on a write under its `HOME/.weft`. A direct
  `go test ./test/e2e/...` relies on the private `HOME` above.
- **Open any store a live subprocess may hold through `e2eutil.OpenCapstoneDB`**
  (`internal/e2eutil/capstone_db.go`): one connection, `PRAGMA busy_timeout=5000`,
  and test cleanup. Root `capstone_db_test.go` keeps its two regressions. AJ's
  source census recurses through all harness Go files, including the importable
  helpers, excludes `testdata/`, and pins the exact reviewed bare-SQL exceptions in
  both directions.
- **Never `UPDATE task_queue` or `INSERT` to inject workflow or task state.** Write
  a tier-1 `.weft/process.yaml` (declare its gates) or set the project's
  `process_name`, then dispatch through the real CLI or MCP path.
  `runtime/af_bundled_only_gate_runner_test.go` and
  `runtime/af_resume_workspace_test.go` are the reference harnesses
  (`e2eutil.AFStartWorkerWithBinary`, `e2eutil.StartMCPWithBinary`,
  `e2eutil.SeedAFVerificationWorkspaceAt`). The reasoning is in
  [e2e-capstones.md § Rules learned the hard way](e2e-capstones.md#rules-learned-the-hard-way).
- **Never fire the real desktop notifier.** Tests that attach it must shim the
  notifier command (`runtime/desktop_notifier_live_test.go` shows how). The shared
  local-worker factory installs checked `osascript` and `notify-send` shims before
  starting MCP or workers; keep that ordering.
- `verification` needs a real `go` on the hermetic PATH and a buildable module in
  the sandbox, and the stock path never visits `design_ready`. An MCP session
  started before `.weft/daemon.db` exists can redispatch: the escalation store is
  opened lazily (`internal/daemon/escalation/lazy_store.go`).
- **A fake engine must speak the stream the runner asks for.** Staged codex runs
  are native sessions invoked with `--json`, and the runner reads the session's
  thread and completion from that event stream. Start from
  `e2eutil.WriteFakeCodex` (`internal/e2eutil/local_worker.go`), which emits it;
  a hand-written fake that prints only plain text fails for that reason, not the
  one under test. A capstone oracle names the terminal cause it expects, so a run
  that fails for another reason cannot pass as the intended failure.

## Observing results

**Assert at the boundary**: rows, exit codes, structured envelopes, never log
substrings. A subtest that cannot be reached end-to-end is written as an honest
sentinel and says so.

**Read worker gate evaluations through the public action, not SQL.** Use
`weft tasks list_gate_evaluations --task-id <id>` (MCP
`tasks action=list_gate_evaluations`). Its `status` is `ok`, `empty` or
`recording_unavailable`, and an `unavailable` gate outcome is a recorded row, not
missing data. Raw SQL on `task_progress` remains only for the non-gate exceptions
listed in PR #1315.

**When a log line is the only observable, prove the log can show it.**

- A worker started with `--silent` installs no INFO handler, so the process keeps
  the CLI default level and its stderr file holds only ERROR records
  (`configureLogging` in `internal/cli/root.go`). Set `WEFT_LOG_LEVEL=INFO` in the
  worker's environment.
- Plugin-side log lines reach the host as stderr and are re-logged by the host as
  DEBUG `plugin stderr` records (`internal/plugin/transport_stdio.go`). A plugin
  INFO line, such as `worker startup worktree prune complete`, is therefore visible
  in the worker's log only at host level DEBUG.
- Pair every absence assertion on a log with a same-run positive control: a line
  you know is emitted at the same level, found in the same file. Without it, "the
  line is absent" cannot be told apart from "the log could not have shown it".

**A failing test's `t.Errorf` and `t.Logf` lines are buffered and flushed at
completion**, so their timestamps are flush times: they establish order, never
elapsed time.

**Capture each package's exit code on its own line** when you run the e2e packages
yourself (for example `go test … ./test/e2e/runtime; echo "runtime rc=$?"`, one
package per command). A pipeline through `tee` or `grep` reports the last
command's status, and a loop that prints only the final status hides an earlier
package's failure.

## The hand-written gate inventory pin

`capstones/ae_capstone_test.go` pins the whole gate inventory as a hand-written
string constant (`aeCapstoneInventory`), compared against the live list scraped
from the validator's stderr. **Adding a gate to `gatecatalog.Entries` breaks it,
and nothing warns you in advance**: a consumer-graph search cannot resolve the
literal to an imported symbol, and `verify-generated` is blind to it because a Go
constant is not a registered generated output (a doc-region target in `.weft/doc-generators.yaml` or a whole-file `GENERATED_OUTPUTS` registration). It cannot be derived: `test/e2e` is
outside `plugins/weft-local/`, so Go's internal-package rule forbids importing
`gatecatalog`, which is why the copy exists.

It is a sound guard, not debt: it compares against the live inventory, so it fails
loudly and cannot pass while stale. Update the constant and keep the comment
explaining why it is hand-written. Never delete the pin or loosen the assertion to
clear a red.

## Known intermittent tests

These tests fail intermittently on unchanged code. Each entry gives the symptom
that identifies it:

- Historical host-package intermittents: `internal/daemon/dispatch`
  `TestAdhocPoolCapabilityWiring/absent` and `TestAdhocRangeStopsAtEndBeforeEndWork`
  returned `capture arguments unavailable ... input/output error` under heavy
  fast-exit load. Bounded capture regressions now cover coherent readable-argv
  recovery and persistent-unreadability refusal. A natural fast-exit workload
  also reproduced argument EIO; this does not establish the kernel cause or a
  stable rate. Separately, observed commands returned the generic `observed
  process identity/census uncertain` without historical latch provenance. Only
  whole-table list EIO/EINTR/EAGAIN now qualifies for recovery after successful
  post-join coverage of every retained identity with no other anomaly; reason
  records recovery and outage count. Unverifiable rows and identity anomalies
  still fail closed. Injected faults and natural measurements are recorded as
  separate populations; the old generic message cannot attribute its latch.
  Do not classify a new uncertainty as this resolved narrow case without its
  site/cause evidence. The detached-and-reparented-during-gap discovery limit
  remains; this is not containment.
- `runtime/` `TestAFEscalationReleasesQueueRow`: `no such table: escalations`
  while waiting for the escalation row, before any worker stop. Cause not yet
  established.
- `runtime/` `TestGateUnavailableAbsentDefaultE2E`: `no such table: escalations`
  past a short poll while the lazily created schema lags.
- `capstones/` `TestWorkerPathConcurrencyCapstone/HostPersistentIsolation`:
  `worker execution drain unconfirmed` under heavy load.
- `runtime/` `TestWorkerConfiguredConcurrency/persistent_parallel`: `concurrent lease
  limit exceeded: got 3, want <= 2`, preceded in the worker's stderr by `lease poll error
  ... database is locked (5) (SQLITE_BUSY)`. Cause known: when a lease grant commits and
  a later step of the same call fails, weft-local returns INTERNAL without releasing the
  committed lease, and the worker leases another task. It passes alone; under load it
  can fail several gates in a row. The fix is tracked.
- `capstones/unifieddispatch` `native_short_lease_crashes/scheduler_worker_hard_kill`:
  the task blocks with `cannot confirm lease renewal`. Cause not yet established.
- `internal/daemon/adhoclease` `TestRenewalDriverBusyWaitIgnoresCancellation`:
  `driver busy wait not reached`, from a wall-clock poll under load.
- `internal/cli/enrolltest` `TestAdhocEnrollConcurrent`: `neither concurrent enrollment
  completed` under load.
- `internal/daemon/dispatch/adhoctest` `TestAdhocPrivateStoreForeignPush/control`, and
  `internal/daemon/dispatch` `TestAdhocFixRoundRemoteRefChangeRequiresRecovery/false`:
  `recovery_required` (exit 7) instead of `escalated` (exit 3), with `workspace renewal
  record stale; retrying next renewal ... lease is settling a terminal report` in the log.
  A product race, not a test defect: a renewal reply that lands after settlement begins
  is refused, and that refusal reaches the recovery disposition write. The fix is tracked.
- `capstones/` `TestASCapstone/m_scheduler_and_worker_single_dispatch`: `the worker never
  ran the redispatched task: runs=2 want >2`. A test defect: the arm reads its run
  baseline after the redispatch, so a worker that starts the task first is already
  counted. The fix is tracked.
- `internal/cli` `TestWorkerLogCollectorPostExitPersistenceBackstop`: `collector survived
  post-exit persistence backstop: <nil>` on a loaded CI runner. Cause not yet established.
- `internal/cli` as a package: under heavy load it can reach `go test`'s
  package timeout, which names whichever test happened to be running
  (often `TestStorageReadCLI`). That test is not the cause; see
  [internal/cli/AGENTS.md](../../internal/cli/AGENTS.md) for where new
  process-heavy tests belong.

The historical `TestWorkerPathConcurrencyCapstone` failure `MCP producer join:
exit status 2`, with `send on closed channel` in the child stderr, was a task-event
socket shutdown race. The listener loop closed the event channel while a connection
handler could still deliver to it. `SocketSubscriber` now closes active connections
to unblock pending reads, joins all connection handlers before closing the event
channel, and retains nonblocking delivery so a full, unread channel cannot wedge
shutdown. Deterministic delivery-barrier, unread-channel, and idle-peer shutdown
regressions live in `internal/taskevents`; treat this panic as a regression if it
recurs, rather than attributing it to load. Other producer exit failures still need
their own stderr diagnosis.

Two capstone crash subtests once failed under load because they read evidence
before its producer had finished, and now wait for the real boundary; treat a
recurrence of either symptom as a regression. `unifieddispatch`
`native_short_lease_crashes/live_holder_expiry` (`lease lost: expired`) had its
relay hold renewals from the grant, so worker startup had to fit inside one lease
TTL; the test now arms the hold once the engine reaches its state boundary.
`TestWorkerPathConcurrencyCapstone/WorkerCrashLogs` (`crash section missing`)
read the crash file when the worker exited; it now waits for the log collector's
capture receipt. A second cause surfaced later under full-suite load: Go writes the
fatal dump to stderr as well as to the `SetCrashOutput` crash pipe, so the ordinary
log also holds the whole goroutine dump, and its length grows with the number of
live goroutines. A fixed `worker logs --lines` window could then hold only dump
frames, dropping the pre-crash record the arm asserts. The arm now sizes the window
from the ordinary file's line count after the receipt, so it reads the whole record.

`runtime/` `TestDogfoodCanary_FirstSessionMode1MCP` does not depend on the
caller's `WEFT_RUNTIME_DIR`. It strips the inherited value, runs one subtest
with its own 0700 runtime directory and one with none (the server's default
under the fresh HOME), and pins that environment contract in a third subtest,
so it is safe to run with the variable exported.

If one fires on an unrelated diff, cite its symptom above. Rerun it, or measure a
rate with `-count=N` under load, only as
[maintainer-guide.md § Proportionate verification](../maintainer-guide.md#proportionate-verification)
allows. Never raise a deadline or add a sleep to hide one. Capture the failure
log before re-running CI (`gh run view --attempt 1 --log-failed` retrieves it
afterwards).

## Headless capture and startup contracts

Headless capture runs in a separate same-binary collector session. Blocking pipes
preserve ordinary-output backpressure: accepted output is sanitized before disk,
never dropped to relieve pressure. Weft-owned producers use separate framed
streams; engine invocations get their own stdout/stderr pipes. Acknowledged secret
registration precedes launch or refresh publication. Each stream uses the shared
redaction matcher and streaming sanitizer, retaining incomplete literal prefixes
across chunks and records. Within-source order is preserved; cross-source ordering
follows sanitizer readiness and can be approximate. Structured values are sanitized before formatting;
pattern and PEM masks are planned on original bytes before any replacement.

A configured secret written contiguously on a separable stream is masked, even
when split across chunks or records. A single producer that inserts bytes inside
a configured secret on an exact stream can persist the separated pieces (for
example, "ABC!DEFGH" for "ABCDEFGH").
Unframed shared descriptors include worker stdout/stderr, runtime crash output,
and engine descriptors inherited by descendants. Their sanitizer masks every
contiguous occurrence of a credential window the size of the admission floor
(`redaction.MinEnvValueLen`). A candidate suffix stays private across reads
until it can be decided. A foreign write can interrupt a literal. Each remaining
contiguous run at least as long as the floor is masked, and shorter pieces may
remain visible. Reversible encodings and reconstruction across arbitrary gaps
are outside this guarantee.
Unknown secrets cannot receive an inventory-based guarantee. Identifiable plugin
diagnostic streams retain exact mode so unrelated progress remains readable.
Unframed source-probe and stdio executor stderr are sanitized before becoming
errors/events; the stdio reader keeps draining and forwarding safe output on its
acknowledged owned stream after its retained diagnostic reaches the cap. Core
Git-clone diagnostics use the worker context's host sanitizer before decoration.

The Go runtime's crash-copy destination is a pipe owned by the collector, never a
raw regular file. A durable lost receipt is synced before capture becomes ready.
A crash-observation watchdog releases blocked fatal writers by draining and
discarding if capture cannot finish; post-exit persistence has its own deadline.
There is no deadline guarantee before the first private crash-pipe byte is observed. A dead
collector loses the dump; there is no raw-file fallback. Completion is recorded
only after sanitized ordinary/crash data is synced. Ordinary input failure or
truncated managed frames latch capture failure without cancelling crash drainage.
An explicit clean-shutdown event starts bounded ordinary drainage independently
of worker death; accepted prefixes finish masked, including when descendants keep
raw writer handles open.

Each ordinary, rotated and crash file has capture-owned generation evidence bound
to the opened inode and immutable birth identity. Printed marker lines cannot
forge that evidence. Readers verify the same open descriptor they read, reject
missing or mismatched evidence, and exclude headers from line counts. Rotation
moves data and evidence together; a reader in the rename window fails closed.
Native Darwin birth identity and Linux opened-fd statx birth identity are required;
unsupported identity queries refuse capture rather than trusting inode reuse.
Other platforms do not fall back to raw capture; headless capture is unavailable.
Plain text readers see the new headers and labels; use the upgraded worker-log
reader for generation verification.

`worker logs` refuses pre-upgrade or mismatched files by default. Explicit
`--allow-legacy` prints a warning to stderr before any output, then sanitizes with
the reader's current credential inventory. Unverified ordinary and crash input uses
the shared fragment rule. Verified records in a mixed selection use exact
matching. It never repairs or rewrites old files. Short fragments or unknown old
secrets may remain. The MCP logs action shares this
policy through `allow_legacy` and returns warning metadata. Legacy lines, including
label-looking payload, have unknown provenance and remain visible under the
`unknown` filter. Verified new logs have fixed per-line source labels, never labels
derived from content. See [runtime log migration](daemon-config.md#worker-log-migration)
for deleting old files.

`TestWorkerLogCapture_RawInterleavingRedacted` inspects actual active/rotated
files across raw fd and engine routes; it acknowledges engine output only after
the real live tee forwards it. Owned-stream separation and hold-back have
independent mutation tests that verify routing as well as the persisted
result. `TestWorkerLogCaptureLargeSIGQUIT` awaits both worker exit and collector
completion before inspecting a dump. The trickle-reader, truncated-frame,
inherited-writer clean-Close and receipt-sync failure tests separately prove
fatal-write release, crash finalization and honest loss reporting. Run the native
process tests on Darwin and Linux; cross-compilation does not prove drainage.

A detached startup has one preparation deadline. Registration and a
runtime row mean prepared; only the parent's commit releases checkpoint resume
and polling. Refusal cancels and joins the owned attempt; uncertain rollback is
reported explicitly. Direct-headless fixtures must supply the same inherited
startup control/status descriptors instead of bypassing commit/abort.

Collector loss first discards structured logging and redirects fd 1/2 to the null
device, then cancels the existing worker context. Core retains its prepared
terminal-report/checkpoint and process-group teardown contracts. The outer hard
fallback is the existing five-second terminal budget plus five-second CLI pipe
allowance; a forced exit does not prove engine absence or terminal acceptance.
Tests of normal cancellation, raw EPIPE and fatal SIGQUIT are separate contracts.

`TestWorkerLogCapture_RealCollectorClosedReaderEPIPE` deliberately leaves worker
supervision unattached while running the real capture startup and real collector.
It kills/joins that collector, verifies the captured pipe and requires an EPIPE
receipt from the actual write. Retaining the production reader must turn this
specific test red. A supervisor-induced exit or a tiny substitute pipe is no
proof of production endpoint ownership. Execute the early bootstrap, fd swaps,
SIGPIPE and session tests on Darwin and Linux; cross-compilation is insufficient.

## Worker timeouts

`test/e2e` worker timeouts use the generous `workerLeaseTimeout` (local to
`test/e2e/runtime/local_worker_test.go`) and `e2eutil.WorkerTerminalTimeout`
(`test/e2e/internal/e2eutil/local_worker.go`) for robustness under serialized CI
load. Do not tighten them.
