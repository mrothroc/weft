# Two-host make check-full

`make check-full` is the deploy gate on the exact commit.
The split is opt-in and covers the same Make targets and package invocations
in the same native build context. A successful shard is partial evidence.
Keep the direct exit status from `combine` as the single split verdict.

## Prepare the hosts

Use two distinct trusted hosts with matching native GOOS, GOARCH, pinned Go
distribution, GNU Make version and semantic Go build profile. Use the
[contributor toolchain setup](../../CONTRIBUTING.md#local-toolchain-and-linter-recipe)
and provide a usable `flock -o` on each host. The operator authenticates the
hosts and transfers manifests and receipts over a trusted channel. A digest
binds bytes and attempt identity.

Start on each host in an independent clean detached worktree at the expected
full SHA. Use Python 3.11 or later. Choose absolute evidence paths outside the
checkout and reserve a new directory for each attempt. Keep `TMPDIR` in the
same local lock namespace used by ordinary check on that host. The split uses
the existing correctness lock and CPU scheduler and a fresh HOME under the
runtime-isolation checker for each main phase.

Use automatic toolchain selection and the checkout's active Go workspace.
The tool uses a controlled environment that retains the normal executable
search path, Go caches, repository access and proxy configuration. Clear
caller overrides for workspace, platform, build selection, runtime, timeout,
package selection and scheduling. The supported `GOFLAGS` are empty for
normal use and `GOFLAGS=-count=1` for the symmetric uncached measurement.

The non-root Linux workbench is ineligible with the current evidence. Each
Linux host needs an operator-issued admission after both process-path fixes
land. An admission includes the host's unprivileged UID and native process
view, the matched profile, the two landed fix SHAs as ancestors of the
qualification and requested commits, and independent successful native
process-identity, runtime-isolation and full gate evidence from the
post-fix qualification. A changed user, boot, process namespace, procfs
mount, platform or toolchain requires requalification. A Linux host needs a
Linux peer with the same architecture and toolchain. Darwin and Linux, or
different architectures, cannot share a verdict.

For an admitted Linux pair, pass `--linux-admission-0` and
`--linux-admission-1` to `request`. See `request --help` for the JSON field
names. Use the exact `hostname`, the profile from the qualified manifest
and references to the qualification logs. The procfs mount fingerprint is
the SHA-256 of the canonical JSON list of lines in the host's process mount
table with mountpoint `/proc`. Missing admission refuses. Linux
cross-compilation supplies no native admission.

## Run the gate

In these commands, `sha` is the full commit, `ev` is an absolute evidence
directory on the current host, and `m4_host` is the M4's `hostname` output.
Use the same file contents on both hosts. The absolute evidence directories may
differ. Each invocation is from the exact checkout on the named host.

On M1, create the manifest and the current request:

```sh
mkdir -p "$ev"
tool=tools/check-shard/check_shard.py
python3 -B "$tool" manifest --commit "$sha" --output "$ev/manifest.json"
python3 -B "$tool" request --commit "$sha" --manifest "$ev/manifest.json" \
  --host-0 "$(hostname)" --host-1 "$m4_host" --output "$ev/request.json"
```

Transfer those two files to M4. Start these commands concurrently, from
the respective worktree. The runner performs `make build` before each
shard's checked main execution. The leaf evidence directories must be new.

```sh
# M1
python3 -B tools/check-shard/check_shard.py run --commit "$sha" \
  --manifest "$ev/manifest.json" --request "$ev/request.json" \
  --shard 0 --evidence "$ev/m1"
# M4, using the local ev directory on that host
python3 -B tools/check-shard/check_shard.py run --commit "$sha" \
  --manifest "$ev/manifest.json" --request "$ev/request.json" \
  --shard 1 --evidence "$ev/m4"
```

Once both commands have returned zero, transfer M4's `m4/shard-1.json` to
`$ev/shard-1.json` on M1. Keep both hosts' command logs. Finish on the same
M1 worktree and record the direct combined status:

```sh
python3 -B "$tool" finish --commit "$sha" \
  --manifest "$ev/manifest.json" --request "$ev/request.json" \
  --evidence "$ev/m1" --peer-shard "$ev/shard-1.json"
python3 -B "$tool" combine --commit "$sha" \
  --manifest "$ev/manifest.json" --request "$ev/request.json" \
  --shard-0 "$ev/m1/shard-0.json" --shard-1 "$ev/shard-1.json" \
  >"$ev/combine.log" 2>&1
printf '%s\n' "$?" >"$ev/combine.rc"
```

`finish` and `combine` never wait or poll for a peer. An absent, partial or
unreadable receipt refuses immediately with exit status 2 and names the
receipt. Finish verifies both successful main receipts, checks the shard 0
worktree, build profile and artifacts, and binds the receipt digests. Each
main receipt carries the build identity and actual wrapped statuses. A retry
creates a new request and both new shard receipts.
If the pair is unavailable or the split refuses, use the single-host
procedure below and capture a fresh verdict.

## Coverage and duration evidence

The manifest comes from the evaluated Make graph and the actual Go package
selection for each suite, including tagged integration, workspace modules
and filtered parity. It contains the ordered original targets, their
prerequisite graph, package contexts, and the two assignments with native
execution inputs. Read the generated manifest for the exact roster rather
than copying lists into an operator record. Environment setup is repeated
where required. Each opaque target and its fixture work run through its
original Make rule. The test package sets are disjoint, and each selected
serialized package uses the ordinary serial recipe with
`-count=1 -p=1 -parallel=1` and `SERIAL_TEST_TIMEOUT` (15m by default).
Parallel packages use `GO_TEST_TIMEOUT` (10m). The manifest records both
limits. The staged plugin is created locally and recorded with the build artifacts.

Placement balances counts of discovered test-bearing package invocations,
keeping integration and nested-module targets indivisible. Packages without
test files remain assigned with zero weight. Counts guide placement. Actual
host elapsed times establish throughput.

For comparison or fallback, on each relevant host use an independent clean
detached worktree at the same commit, leaving `GOFLAGS` unset for the
ordinary control. Keep output and the fresh HOME outside the checkout:

```sh
unset WEFT_RUNTIME_DIR
make build >"$ev/plain-build.log" 2>&1
printf '%s\n' "$?" >"$ev/plain-build.rc"
# Continue only if the build status is zero.
python3 -B tools/check-runtime-isolation/run-isolated "$ev/homes.noindex/plain" \
  make check-full >"$ev/plain.log" 2>&1
printf '%s\n' "$?" >"$ev/plain.rc"
```

For the acceptance comparison, run the selector oracle against the
actual pre-change base from the new checkout:

```sh
WEFT_SHARD_ORACLE_BASE="$base" \
  python3 -B tools/check-shard/test_check_shard.py -v PlainCheckOracle
```

Reconcile the ordinary gate's target graph and Go results with the manifest
and split receipts. Include stock skips, the distinct tag/filter contexts,
the local builds, the two checked main phases and the final receipt binding.
Record the direct plain and combined statuses at the same commit.

For the wall-time comparison use comparable load and cache conditions on
both hosts. If comparing uncached tests, export `GOFLAGS=-count=1` before
both plain benchmark runs and all split commands, including manifest
generation. Use fresh worktrees and evidence for each observation. Time
the single-host `check-full` from isolated invocation to direct result and the split from
the first isolated main launch through receipt transfer, finish and combine
using one controller monotonic clock. Record both host-local main elapsed
times, the finish time, the setup overhead, host load, and the end-to-end
elapsed time as well. Compare the split wall time to 70% of the faster
single-host wall time, and preserve the measured result and its cause if
that target is missed.
