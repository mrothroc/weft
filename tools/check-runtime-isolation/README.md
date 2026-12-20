# Weft home metadata isolation guard

Run gates only under a fresh per-run HOME. The launcher creates the new leaf
and clears the runtime and authority overrides:

```sh
run_home="$(mktemp -d)/homes.noindex/check"
tools/check-runtime-isolation/run-isolated "$run_home" make check
```

Direct checker invocation requires an independently prepared per-run HOME.
If the watched HOME matches the invoking account’s registered home by directory
identity, including through an alias, the checker returns 2 before starting the
command with `reason=real_home_unsupported`. Unverifiable home identity returns 2
with `reason=home_identity_unverifiable`.

The checker snapshots **all of the per-run `HOME/.weft`** before and after the
command, skipping **`runtime/workers` before stat** and preserving the exact
identity-verified foreign-run exclusions below. Complete validated foreign-content
weft-local cache entries also qualify under the whole-run correlation rule below
(KB bb3495e4, operator amendment to e7248a35, 2026-10-25). It is an observer: it does
not change HOME, cache locations, Go flags or any other environment variable for
the wrapped command. There is no cache allowlist.

A checked change returns **1**; an unreadable snapshot, helper/build failure, invalid owner
metadata or unlaunchable command returns **2**, never clean. Otherwise it returns
the command's own status, including a nonzero status. The command rc is printed
separately. The checker neither cleans operator artifacts nor stops their owners.
Use a **synthetic HOME** for tests and reproduction. A non-empty
`WEFT_RUNTIME_DIR` in the wrapper's environment returns 2 before the command
starts: an override would direct the command away from the monitored default.
An unset or empty override is accepted.

The checker also returns 2 before the command starts, with
`reason=marked-temp-ancestor`, when the temp root has `.weft` or `.git` at or
above it. The temp root is resolved as Go's `os.TempDir` resolves it (`TMPDIR`, else `/tmp`),
following symlinks. The observed HOME is skipped. A test child resolves its project root by walking up
from its working directory to the nearest `.git` or `.weft`, so under such an
ancestor it would open or create that ancestor's `.weft/sdlc.db`, outside the
observed HOME. Refusing is deliberate. Watching that ancestor instead would
snapshot a store other live processes may be writing, and the refusal names the
ancestor so `TMPDIR` can be moved. The marker test is a superset of weft's own
project-root rules. The checkout itself is not covered: tests always start inside
it, and writes there fall under the separate rule that a test never writes into
the checked-out tree.

The scope line names the absolute `.weft` root, the exact pre-stat skip,
`foreign=identity-verified-registered-runtime-targets(A/B)` and this exact suffix:

```text
foreign=identity-verified-registered-runtime-targets(A/B) cache=validated-foreign-content(weft-local;whole-run:no-own-write+no-unattributable-cache-write;writer-unproven) residual-foreign=prune-without-own-materialization(including-tools/prune-bundled-cache;future-regressions)+leaked-non-tree-test-fixture-bundles observation=final-state-metadata+bounded-cache-content
```

It appears before execution and on the result. Findings
have stable types `weft_home_isolation_created`, `weft_home_isolation_modified`
and `weft_home_isolation_deleted`, each with `path=<absolute-path>`.
`weft_home_isolation_cannot_evaluate` names the monitored path and cause and
returns 2. An existing file's mtime, ctime, size, mode, device and inode are
compared, so a same-size marker rewrite is observed even if mtime is restored.
Bounded cache/reference and owner-metadata exceptions read contents; other
ordinary files are not hashed or opened.

The one exception is the exact path `$HOME/.weft/auth.json` (KB de517153): an
installed storage provider rewrites it, temporary file plus rename, on every token
refresh. Created, modified and deleted are all exempt for that path only, and the
scope line prints it as `exempt=auth.json(KB de517153)`. The `.weft` directory's
own metadata change is exempt only when `auth.json` is its only changed direct
child; any other changed child keeps the directory finding. Near-miss paths such as
`auth.json.bak` or `plugins/auth.json`, and every other operator write, remain
findings even when a foreign run qualifies for exclusion. Preserve the evidence and
**rerun with a fresh isolated HOME**; do not undo a write or stop its owner.

## Cache content provenance and whole-run correlation

There is one cache exclusion decision for the **entire observed invocation**.
Any own-entry create, modify, delete, identical-byte replacement, directory change,
or marker-only rewrite disables **all cache exclusions**. Any unattributable change
anywhere in `HOME/.weft/cache` also disables all of them. Every cache delta then
remains a typed finding, including otherwise-valid foreign entries. A foreign
delta encountered before a later own delta cannot be excluded early. Auth refreshes
remain non-cache findings and their contents are never read.

The existing offline-built Go probe obtains the tested checkout's embedded
reference through `plugin.BundledPayloadReference`, which calls the materializer's
existing `bundledPayloadDigest`. Marker checksums use that same Go sorted-pair
reducer through `BundledChecksumDigest`; Python has no payload-digest port. Actual
runtime executable bytes override the inventory slot, exactly as in materialization.
Physical staged fingerprints and the complete file set are checked before/after
execution. A placeholder-only checkout has **no own digest** and disables every
cache exclusion. Reference drift retains every cache delta. Invalid reference,
build or protocol inputs return rc2; there is no installed-binary fallback or
automatic staging.

Only complete physical entries immediately below `cache/bundled-plugins/weft-local`
or `cache/bundled-plugins-v2/weft-local`, named `<version>-<digest16>`, can qualify. Validate the
closed marker schema, canonical checksum paths, aggregate digest, exact payload
and directory set, ownership/modes, **every file's bytes including the executable**,
contained manifest identity and basename's version/digest prefix. Symlinks, hard
links, special files and unknown content never grant exclusion. No-follow reads
are pinned to raw snapshot metadata; file/directory bindings are rechecked after
hashing. Before evidence is retained for deletion. Detected races fail closed.

| Delta | Proof required, in addition to a clear whole-run guard |
|---|---|
| Complete foreign entry created | Full coherent after evidence; digest differs from the tested reference |
| Foreign marker-only rewrite | Both endpoints fully validate with the same identity/checksums; includes same-size/restored-mtime rewrites |
| Foreign identical-byte rewrite or re-extraction | Both endpoints fully validate with the same identity/checksums |
| Whole foreign entry deleted | Full coherent before evidence; entire subtree absent after |
| Partial deletion, changed identity, unreadable/corrupt marker, checksum/name mismatch | Unattributable; **all cache deltas become findings** |

An unchanged invalid or own entry does not veto a valid foreign delta. Own
detection uses the reference's expected entry path even if its marker is corrupt
or overwritten. Both cache generations share the whole-run guard. Unknown plugin
trees, loose cache files, changes to persistent lock files, surviving temp entries,
and unexplained shared-parent changes are unattributable. Only ancestor
time/size effects from fully explained namespace deltas and empty 0755 cache
scaffolding can be normalized; mode/type/inode and unknown siblings remain checked.
An independent timestamp touch beside a marker-only rewrite remains unattributable.
No cache scaffolding is normalized when the guard disables exclusions. Runtime
scaffolding retains its existing 0700 rule.

After complete classification, stderr prints:

```text
weft_home_isolation_cache_correlation reference=<stable|unavailable|changed> own_write=<true|false> unattributable_write=<true|false> exclusions=<enabled|disabled> reasons=<reasons|none>
```

Only with exclusions enabled does each excluded entry print its proof:

```text
weft_home_isolation_foreign_cache change=<created|modified|deleted> path=<JSON-quoted-absolute-path> proof=<create/full-after|marker-rewrite/full-before+after|content-rewrite/full-before+after|delete/full-before> content_digest=<full-sha256> tested_content_digest=<full-sha256> binary_sha256=<sha256> tested_binary_sha256=<sha256> binary_relation=<same|different> integrity=all-files+aggregate+name observation=<after|before+after|before> correlation=no-own-write+no-unattributable-cache-write writer=unproven excluded=true
```

No foreign exclusion proof is printed with a disabled guard. A changed invalid
entry additionally prints `weft_home_isolation_cache_unattributed change=... path=...`
with a stable `reason=... excluded=false`; ordinary typed findings identify every
retained delta. An unreadable/corrupt marker with observable metadata is rc1 and
a run-wide veto; inability to obtain metadata or run the helper is rc2. The
wrapped command's rc is printed separately.

Evidence budgets per snapshot: 60 seconds, 1 GiB read, 256 entries, 4096 payload
files per entry, 4096-byte/64-component relative checksum paths, 1 MiB marker/manifest,
and payload bytes per entry capped by
`bundled.MaxAggregateBytes`. Exhausted evidence for a changed entry vetoes all
cache exclusions. `weft_home_isolation_cache_snapshot` lines report time/bytes;
`cache_overhead.py` measures 13 entries copied from the tested staged bundle in
a synthetic HOME, without reading the operator cache for that measurement.

**Residual reach:** checksum/content differences do not authenticate the writer.
A future regression that prunes without materializing the own entry can be
classified foreign, as can a leaked test-fixture bundle with a non-tree digest,
provided no other cache delta vetoes exclusion. A command can also copy or touch
another complete valid bundle and qualify. The manual `tools/prune-bundled-cache`
is an existing prune-without-own-materialization example: its deletion at
`tools/prune-bundled-cache/main.go:203` reaches `RemoveAll` at `:439`, while binary
probes use temporary caches at `:292`. Its tests isolate HOME and cache through
`isolateCache` (`main_test.go:19-27`); see
[manual maintenance](../../docs/maintainer-guide.md#pruning-leaked-bundled-plugin-cache-entries).
Manual concurrent pruning is foreign operator activity; a test-isolation regression
there is an accepted missed-write class. There is **no special case** for that tool.
The before/after guard cannot observe every transient/restored own write or prove
historical non-reference. This states the available evidence and residual reach
following ADR 0016 (Accepted) and ADR 0017 (Proposed; not operator-ratified), rather
than claiming an event trace or causal writer proof.

## Exact runtime exclusion rule

Only `.weft/runtime/workers` is skipped **before any stat, open or traversal**,
by its exact relative location. `.weft/workers`, `.weft/cache/workers` and any
other same-named entry remain checked.
There is no blanket exclusion of workspaces, effect locks, or owner metadata.
An additional exclusion requires all of the following. Paths in this protocol
are relative to `.weft/runtime`; the probe/census and eligibility rules are
unchanged, and the checker qualifies their exact targets with `runtime/` when
comparing the full `.weft` snapshot:

1. A valid, bounded, private, user-owned `run-owners/<registration-id>.json`
   identifies exact targets in the closed owner schema.
2. One of the following rules holds against a census completed **before the
   checked command starts**:
   - **A:** the owner's PID and exact kernel birth identity occur in that census.
     This is causal proof that it cannot be the later command's descendant.
   - **B:** the recorded parent's PID and exact kernel birth occur in that census;
     that parent is still live with the exact recorded identity; its PID is
     greater than 1; and the live owner's **current PPID equals its recorded
     PPID**. Missing or uncertain parent evidence never qualifies B. The same
     rule applies on every OS; a different process group is insufficient.
3. A final live process probe matches the owner's recorded start identity and executable,
   including the exact canonical birth (the roster tolerance alone is insufficient).
   Dead, exited, unsupported, unreadable, recycled or otherwise uncertain owners
   remain checked. An owner first seen after the census qualifies only under B.
4. The snapshots pin the same target and registration device/inode. Workspace
   allocations must be physical private directories; native locks and their
   `.anchor` must be private regular files with the recorded shared inode.

Only exact `workspaces/<common-directory-hash>/<workspace-id>` subtrees, exact
`adhoc-effect-locks/<hash>.lock`/`.lock.anchor` pairs, and their registration files
are removed from comparison. Ordinary command-descendant allocations and unknown
siblings remain findings, including when the creator scrubs its environment,
changes process group, or exits before the final snapshot. The adoption exception
below limits historical descendant coverage. The single `proved_foreign_owner`
predicate contains both census checks and the recorded/current PPID guard.
Every exclusion reports its arm, registration, owner and targets; B additionally
reports the parent PID/birth and current PPID.

New version-2 records capture the creator's PPID and attempt that parent's kernel
birth/executable through `procidentity`. Creator topology reads bracket parent
identity capture and a second parent live probe; a final creator live probe must
match exactly. A changed creator birth or PPID refuses registration. If creator
topology is stable but parent identity is unavailable, the record has no parent
identity and can qualify only A. Final validation similarly brackets live parent
reads with coherent creator topology and rechecks owner liveness. Observations
share a bounded context and do not constitute an atomic historical process trace.
Version-1 records remain readable and qualify only A. Old checkers reject new
version-2 records; use the rebuilt host and checker together.

Unpublished `run-owners/.pending-<registration-id>` entries are never read as
owners and never grant exclusions. Only exactly 32 lowercase hexadecimal digits
after `.pending-` qualify; other unknown names still return 2. Pending entries
remain in the metadata snapshots: an unchanged orphan preserves the command's
status, while a surviving pending entry created during the command is checked
and returns 1. No pending files are cleaned by the checker.

The guard takes complete metadata snapshots before applying exclusions. An
unreadable foreign allocation still returns 2. Shared ancestors remain checked
for type, mode, inode and visible child names. Their time/size deltas are ignored
only when a namespace difference consists entirely of excluded children or their
proven empty private scaffolding. Newly created/deleted private scaffolding can
compare as absent only when every observed descendant is excluded.

## Reads and identity reuse

Outside the bounded cache/reference exception above, ordinary operator artifact
**contents are never read**. This includes auth.json, worktree
files, Git/control records, lock contents, logs and worker registry records.
The other exception is the small closed owner-metadata schema: only version,
registration ID, process PID/start/executable and exact target path/inode facts
are read, with a size cap and unknown-field rejection. Filesystem symlinks are
never followed, including ancestors, targets and metadata paths. Malicious
metadata cannot grant access to `workers` or an arbitrary excluded prefix.

A repository-local Go helper reuses `internal/procidentity` and the
`core/execproc` census contract and serves the shared Go bundle identity/reducer
operations. Python does not parse `ps` or `/proc`. The wrapper
builds the helper once in a private temporary directory using the invoking Go
setup, with module downloads disabled. Set the repository's pinned Go first on
PATH and preserve explicit `GOMODCACHE` and `GOCACHE` values when changing HOME
for tests. A missing build prerequisite is rc2; there is no installed-binary
fallback.

Producer integration: persistent-project pool and ad hoc composition both use the
host managed-provisioner decorator. The ad hoc authority guard remains outside it.
The writer adapter preserves the managed provider's historical normalization of
legacy default-root aliases; read-only gate traversal still rejects such aliases.

Native lock attribution is published only by a call that created both the lock
and its anchor. It first opens the lock without following symlinks, takes the
existing flock, and verifies both names against the held inode. Registration pins
that descriptor's inode; the names are rechecked after publication and before the
protected callback. A crash between creation and publication leaves unregistered
artifacts, which remain checked. If registration fails, the callback is **not
called**: acquisition writes no grant or epoch, and the physical pair is retained.
The refusal names the intended absolute owner-record path and cause. If record ID
allocation itself fails, it names the destination directory and allocation cause;
early held-lock/layout failures name the destination directory and target lock.
A retry may use it under the unchanged native authority checks, but does not
retroactively register it. Reopens, renewal and existing-grant fencing do not
rewrite creator metadata. If concurrent calls split creation of the two names,
no call can prove ownership of the pair, so it stays unregistered and checked.
Native authority and same-inode refusal remain independent of attribution.

On platforms without identity support the decorator returns the original
provider, and native lock attribution is skipped. Production behavior is
preserved; no metadata is published and no ownership exclusion is granted.
The checker itself still refuses an unavailable identity helper with rc2.

All scopes from one decorated provider share the allocation-keyed registration
map. Parent or sibling-scope cleanup removes the same exact registration after
successful underlying cleanup. A stale unchanged registration whose target is
already absent grants no exclusion and does not itself create a finding;
recreating its path with a different inode is checked.

## Reach and verification

Rule B is not an unconditional historical non-descendancy proof. Consider a live
non-PID-1 subreaper S present before the gate. The checked command C forks an
intermediate I, which forks owner O. I exits and S adopts O **before O writes its
owner record**. O records S, remains under S, and satisfies every B condition,
despite being C's historical descendant. Rejecting PID 1 and requiring S in the
census do not close this gap. Recorded/current PPID equality catches adoption
after recording; it cannot detect adoption already completed before recording.
The rule is uniform across OSes and does not prevent dispatch/gate overlap.
This accepted false negative is pinned in [test_check.py](test_check.py) by
`test_known_limit_subreaper_adoption_before_registration_is_excluded` (a real
Linux `PR_SET_CHILD_SUBREAPER` and double fork) and
`test_known_limit_subreaper_adoption_before_registration_is_excluded_portable`
(the same predicate facts on every platform). Darwin skips the subprocess case
explicitly because it has no non-PID-1 subreaper adoption. These tests assert the
current exclusion behaviour; they do not claim to close the gap.

The census includes the checker itself, so an owner the checker wraps directly
records a parent that is in the census. Rule B still cannot admit it: the checker
waits for and reaps the command before the final verify, so that owner is never
live there, and B requires a live owner whose current parent is the recorded one.
`test_directly_wrapped_owner_is_checked` pins this with a real owner fixture. A
change that lets a checker child outlive the command must revisit this paragraph.

This is a **final-state metadata projection**, not a filesystem event trace or
an adversarial same-user security boundary. It cannot identify a test writing
inside another live owner's excluded allocation, a deliberately forged valid
registration, or an unrelated transient sibling created and removed during the
same explained ancestor-directory change. A fully restored mutation may also
escape a before/after snapshot. Later-started foreign owners without verified
parent evidence, legacy runs, unattributed pruning and owners that exit before
final verification can still produce a finding. These limits are stated here following
[ADR 0017](../../docs/adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md)
(**Proposed; not operator-ratified**), rather than advertising event-level reach.
See [process identity and census](../../docs/architecture/execproc-cli-primitive.md#observed-launches-and-the-process-census)
and [mutation proof](../../docs/architecture/mutation-proof-method.md).

`isolation_test.go` invokes the Python subprocess suite from the normal root Go
package discovery, so `make test` and `make check` discover it without a Makefile
exception. Fixtures use synthetic HOME, temporary artifacts and only process
groups they start. The suite exercises the production registration writer and
checker. Actual subprocess controls cover live command-created owners, late
external owners, ordinary command descendants, reparented owners and the
documented subreaper false negative. Cache tests additionally run temporary-source-copy
mutations for an observer that materializes the bundle, all-cache-foreign
admission, and disabled whole-run correlation. Each arm requires its control
to detect the mutation, then pass after source restoration. Runtime causal-membership and B's PPID-equality guard are
covered only by those behavioural controls, not by a mutation it executes. A
mutation that removed either guard would have to be verified manually against a
temporary source copy.

Harness setup, orchestration and mutation phases have 90-second watchdogs;
cleanup has 20 seconds. A child owns its existing subprocess cap while its
parent's remaining orchestration budget is paused until reap, including bounded
interrupt/kill teardown. Output never resets a budget. The diagnostic timeout
starts after readiness. The fixture supplies one probe built against its
synthetic bundle. The test launcher calls the checker's evaluator with that
probe. Nested cache controls validate the fixture handle and reuse its exporter
results and probe. Each control uses a private HOME. The placeholder and
reference-change controls copy the repository before changing staged inputs.
Mutation arms copy the source they modify. The real-bundle overhead
measurement and the build-cache controls build probes against their own inputs.

The fixture exporter uses `go test -trimpath` so temporary repository paths
can share Go build-cache entries. The opt-in
`FixtureExporterTests.test_trimpath_preserves_exported_markers` compares the
exact `ISOLATION_REFERENCE_JSON` lines from one trimmed and one untrimmed build
of the same temporary copy. Run it from the repository root. It is opt-in
because the untrimmed build can trigger a separate cold compile.

```sh
GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" \
  PYTHONPATH=tools/check-runtime-isolation PYTHONDONTWRITEBYTECODE=1 \
  python3 -m unittest -v fixture_exporter_tests.FixtureExporterTests
```

The full-home controls plant cache and non-runtime files, rewrite an existing
same-size marker with restored mtime, and check typed findings, scope/status
output, unchanged command environment and the exact pre-stat skip. A token
refresh beside an excluded foreign allocation remains a finding. Manual
source-copy mutation proofs for the root, skip and existing-entry comparison
exercise these controls; those proofs are not automatically run by this suite.

`internal/testutil/runtimeenv.Run` remains the TestMain isolation mechanism. It
creates or inherits an isolated runtime pool; it does not walk the invoking
HOME. Tests exercising default resolution must select a temporary HOME first.

## Worker keychain receipts

Run `python3 -B tools/check-runtime-isolation/check.py --worker-keychain -- COMMAND`
to observe a worker-keychain guard receipt. The command receives a private
`GO_WEFT_TEST_WORKER_GUARD` file. Guarded test calls record the operation, service,
and account class before refusal. Records contain no credential or account value.
The worker mode checks the receipt independently of the command's exit status.
An empty, evaluated receipt preserves the command status. A recorded attempt
returns 1, and an invalid receipt or observer failure returns 2.

Plain check and all three protected split phases use this mode. Split check
sets `GO_WEFT_TEST_WORKER_GUARD_RESULT` to an outside-checkout destination and
requires an atomic result with `command_rc` and `keychain_guard_rc`. The result
destination is removed from the wrapped command's environment. The ordinary
HOME observer still performs its separate metadata comparison. Worker mode
observes receipt-visible test guard calls and does not inspect the OS keychain.
