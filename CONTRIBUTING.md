# Contributing to weft

Thank you for your interest in contributing to weft.

## Development Setup

### Prerequisites

- Go 1.27 or later (use the repository toolchain pin)
<!-- weft:generated id=git-minimum-contributing -->
Supported minimum: Git 2.36.0, for all of weft.
Managed workspaces, engine launch and workspace binding depend on Git 2.31–2.36 features and refuse older Git with a typed error. Other paths may happen to work on older Git but are unsupported.
<!-- /weft:generated id=git-minimum-contributing -->

The minimum comes from `git worktree list --porcelain -z`, introduced in
[Git 2.36](https://github.com/git/git/blob/v2.36.0/Documentation/RelNotes/2.36.0.txt).
Git 2.32 config isolation is covered by this minimum. Git 2.45 lazy-fetch protection
has an older-Git mitigation: partial-clone/promisor repositories are refused.
Git 2.46 empty push-URL reset has deny-only fallback A; see
[the runner contract](docs/architecture/runner-contract.md#cooperative-engine-launch-safeguards).
See the [Git invocation inventory](docs/architecture/git-requirements.md) for floors and sources.


### Getting started

```bash
git clone https://github.com/mrothroc/weft.git
cd weft
make build
make hooks   # install the version-controlled git hooks (see "Git hooks")
```

Working with a coding agent? Its guidance is in the tracked `AGENTS.md` files: a short
index at the repository root and one per package that needs it. Codex, pi and Claude Code
all load them. Don't add a `CLAUDE.md`, because Claude Code then ignores every `AGENTS.md`.
The detail behind the index is [docs/maintainer-guide.md](docs/maintainer-guide.md).

### Local check CPU budget

Local `make check` runs share CPU slots per invoking user on the machine with other
repositories implementing the same scheduling protocol. The slot count is clamped to
`max(1, logical CPUs - 2)`, and each slot sets `GOMAXPROCS` and Go's `-p` to at most
`max(1, floor((logical CPUs - 2) / slots))`, preserving stricter caller limits, so
participating checks together stay within logical CPUs minus two. Unrelated `GOFLAGS`
are retained. This bounds participating Go commands;
it is not an OS CPU quota, and parallel package tests can each use that runtime
limit. Shell tools, unrelated commands, and explicit command-line overrides are
outside its reach. Avoid adding `make -j` when diagnosing CPU contention.

<!-- weft:generated id=check-cpu-slots-contributing -->
`WEFT_CHECK_CPU_SLOTS` sets the slot count (default 2). It must be a positive integer without
leading zeros; any other value exits 2 on every path, including CI, opt-out and nested runs.
Slots live under `/tmp/weft-check-cpu-v1-<uid>`, whose `slots` file records the count the running
checks use as `weft-check-cpu slots=<N>`. Per-slot limits at the default count:

| Logical CPUs | Slots | `GOMAXPROCS` and `-p` per slot |
| --- | --- | --- |
| 8 | 2 | 3 |
| 10 | 2 | 4 |
| 16 | 2 | 7 |

A check configured for a different count than the checks holding slots is refused:
`CPU limiter: checks on this host are running with <stamp> CPU slots, but this check is configured for <N> (WEFT_CHECK_CPU_SLOTS); set the same value for every repository on this host, or wait until they finish`

While a check holds a slot, an unreadable stamp is refused:
`CPU limiter: unreadable slot stamp in /tmp/weft-check-cpu-v1-<uid>; it is rewritten when no check holds a slot`
<!-- /weft:generated id=check-cpu-slots-contributing -->

The repository correctness lock is acquired first, then a CPU slot. A same-repo
waiter therefore consumes no CPU slot. Nested checks reuse the parent's slot.
Participating repositories carry the helper under `tools/check-cpu-budget/`;
keep their slot protocol and limits compatible when updating it. Slots are
independent of repository location and terminal `TMPDIR`. Admission takes
`protocol.lock` in the namespace, compares the stamp with every held slot, and
rewrites the stamp only when no slot is held. Never unlink active
slot files: locks belong to their inodes. Normal command completion and handled
signals release a slot; slot descriptors are not inherited by command children.
Killing the helper with SIGKILL can leave an unbudgeted child behind, so stop a
run through its normal signal path rather than killing wrappers indiscriminately.

Every check sharing a namespace must use the same slot count. A different count is
refused rather than adopted, because adopting it would change a check's CPU budget
without its caller choosing that. A check already waiting for a slot blocks in the
kernel, so it is refused when that wait ends and it rechecks the stamp under
`protocol.lock`, however long it has waited. Brief holds that never
run a command, such as a probe or a just-granted slot being checked, also count as
held, so a mismatched check can be refused just as the host goes idle.

Set a count other than the default only after every repository sharing the namespace
implements this protocol. Helpers from before it ignore the stamp and lock only slots
0 and 1, so alongside them a different count can overbook the host by up to logical
CPUs minus two. Set it host-wide, in the environment every check on that host inherits,
and confirm that slot-runner jobs, interactive shells and agent processes all see it.
A check that does not see it runs at the default and is refused while checks at
another count hold slots, which is the signal that the setting is not host-wide.

`WEFT_CHECK_NO_CPU_LIMIT=1 make check` opts out of CPU scheduling without bypassing
any verification or correctness lock. `CI=true` or `GITHUB_ACTIONS=true` bypasses
scheduling before compiling the helper. Cloud Build sets the opt-out explicitly.
The default count is a conservative scheduling policy, not a measured optimum;
compare serial and bounded concurrent runs on a quiet machine before tuning it.

### Local toolchain and linter recipe

The active `go.work` toolchain directive (or `go.mod` outside workspace mode)
selects the repository compiler. The `go` directive sets the project floor to
1.27.0. Separately, `internal/scripts/check-build-toolchain` checks the two newest
stable Go release series from `https://go.dev/dl/?mode=json`. When Go 1.29 ships,
1.27 leaves that support window even though it still satisfies the project floor.

`make build` and `stage-bundled-binary` run the guard with `--support-only` before
compiling: both the pin and the selected compiler must be supported. Supported
newer compilers can build. `make check`, `check-impl` and `make lint` additionally
require the selected compiler to equal the exact pin. Automatic selection only
switches UP, so a newer ambient Go does not select an older pin automatically.
The guard observes selection and refuses with a remedy; it never downloads a
compiler merely to construct that remedy. Startup/tool failures and unsupported
build environments exit 2; a known unsupported repository pin exits 1.

Support evaluation needs jq and curl 8.4 or newer. The guard bounds HTTPS to a
2-second connection timeout, 5-second total timeout, no retries or redirects,
and a 1 MiB response. It validates and atomically caches release evidence under
`${XDG_CACHE_HOME:-$HOME/.cache}/weft/go-support-window/v1.json` for **7 days
(604800 seconds)**. Evidence source, age and supported series appear on every run;
unavailable evidence/age is explicit. An upstream support change may remain
undetected until this cache expires, including online cache reuse. This bounded
staleness is the chosen tradeoff for offline builds and checks. Missing, corrupt,
future-dated or expired evidence requires refresh; without network the guard
refuses with exit 2 and the remedy. No skip flag exists. Force a refresh with:

```bash
internal/scripts/check-build-toolchain --refresh-support-window
```

The linter release is pinned once by `GOLANGCI_LINT_VERSION` in Makefile, and the
Go checksum-database hash of `github.com/golangci/golangci-lint/v2` at that pin is
recorded in `internal/scripts/golangci-lint.sum`; a pin bump adds its line there.
`make install-golangci-lint` (through `internal/scripts/golangci-lint-bin install`)
downloads the module, refuses it unless its sum matches that record, builds it,
and writes a receipt (module sum and binary sha256) beside the binary in a shared
cache directory keyed by the pin and checksum (`golangci-lint-bin dir` prints it).
`make lint`, the pre-commit hook and the deploy gate's ineffassign check
use only that verified install.
`golangci-lint-bin resolve` refuses an install whose receipt is missing or does
not match, and never falls back to a golangci-lint on PATH or in `~/go/bin`. A gate
host running those checks installs the linter once per pin. Prebuilt release
archives are not used because they are built with the linter's own Go. The binary
must be **built** with at least the repository toolchain, because a linter built by
an older Go cannot load packages for the pinned Go version. Install builds with
that toolchain and records the build Go in the receipt; `resolve` refuses a build
Go older than the repository toolchain (go.work's `toolchain`, else go.mod's, else
the `go` directive), naming both and the reinstall command, and
`make install-golangci-lint` rebuilds it. After a toolchain bump, run
`make install-golangci-lint`: it is a fast no-op when the current build verifies.
The shared ownership decision is in [ADR 0006](docs/adr/0006-shared-linter-pin.md);
the pin now follows the new Go compatibility requirement. Build metadata and
actual workspace lint results are separate checks: a successful rebuild alone
does not establish analyzer support.

The hook and `make lint` verify configuration offline using the JSON schema
embedded in the pinned linter binary. Both call
`internal/scripts/golangci-config-verify`, which runs plain `config verify`.
`make verify-golangci-lint-config-selftest` checks the real config and an unknown
key with unreachable proxies, including both consumer paths. It explicitly
reports a skip when the pinned binary is absent. Never weaken configuration
checks or suppress findings to accommodate an upgrade.

From the repository root, run the following in Bash; stop on any failed step.
Toolchain and linter installation need network or prepopulated module caches.
For an isolated setup, export XDG_CACHE_HOME, GOMODCACHE and GOCACHE to private
directories before running this recipe.

```bash
set -euo pipefail
export GOTOOLCHAIN=auto
. ./internal/scripts/go-toolchain-pin.sh
go_toolchain_pin_resolve "$PWD" || { echo "$pin_reason" >&2; exit 2; }
weft_go_pin="$pin"
weft_go_root="$(GOTOOLCHAIN="$weft_go_pin" go env GOROOT)"
test -x "$weft_go_root/bin/go"
export PATH="$weft_go_root/bin:$PATH"
weft_lint_pin="$(make --no-print-directory -s print-golangci-lint-version)"
weft_lint_bin="$(internal/scripts/golangci-lint-bin dir "$weft_lint_pin")"
if [ ! -x "$weft_lint_bin/golangci-lint" ]; then
    make install-golangci-lint
fi
export PATH="$weft_lint_bin:$PATH"
go version
make verify-golangci-lint-version
weft_lint_info="$(go version -m "$weft_lint_bin/golangci-lint")"
printf '%s\n' "$weft_lint_info"
test "$(printf '%s\n' "$weft_lint_info" | awk 'NR == 1 {print $NF}')" = "$weft_go_pin"
make verify-golangci-lint-config
internal/scripts/check-build-toolchain
make hooks
make check
```

`make lint` lints the whole workspace and currently reports pre-existing findings,
which are out of scope for setup. The gates are the pre-commit hook (new issues
since the parent commit) and `make check`.

If the linter reports a Go version older than the pin, or fails to load packages,
rebuild with `make install-golangci-lint` after putting the pinned Go first on PATH. Once installed, a new shell needs the
same pin resolution and PATH setup, with automatic selection retained.

This repository's `verification.go_test` command selects the pin for you.
The weft-local gate still needs a working Go on PATH for its initial build
and for `go run ./tools/verification-go-test`. The wrapper resolves the active
directive and puts the selected bin first for the exact check, Make and tests.
On a cold cache, its one-command `GOTOOLCHAIN="$pin" go env GOROOT` lookup
may download that toolchain under Go's effective proxy policy. If you see
`pinned_toolchain_unavailable`, provision the named compiler in the gate's
environment or restore download access. For `toolchain_pin_unresolved`, check
the active workspace or module directive. Both failures stop verification
before staging. Plain `make check` still requires the shell setup above.

Do not globally set `GOTOOLCHAIN=local` or export a fixed toolchain version.
Those settings prevent child modules from requesting a newer compiler. The
verification fixtures currently declare Go 1.25 and no longer prove an upgrade
relative to this repository's compiler; controlled upgrade-selection coverage is
a separate follow-up. Toolchain downloads for child modules require network or a
prepopulated cache. Check `go env GOTOOLCHAIN` when diagnosing selection failures.

A gate host that runs offline (no DNS, or `GOPROXY=off`) needs the pinned
toolchain already in the module cache the run inherits. Tests that select the
pin explicitly, such as the `internal/mcp` development-build fixture, resolve it
with `GOTOOLCHAIN=<pin>` and refuse with a typed message naming the toolchain
when it is missing. Seed it once per host while online, from the repository
root:

```bash
GOTOOLCHAIN="$(go work edit -print | sed -n 's/^toolchain //p')" go version
```

When the ambient Go is not the pin, that command downloads it into `go env GOMODCACHE`;
when it is, nothing needs seeding. `tools/check-runtime-isolation/run-isolated`
keeps GOMODCACHE at the invoking user's real cache, so the seeded toolchain is
the one an isolated `make check` sees. Repeat after every pin change.

`make lint-gofmt` resolves and verifies the formatter from the active pin
independently of PATH ([ADR 0005](docs/adr/0005-canonical-gofmt-toolchain.md)).
Its pinned-formatter output does not prove the build shell selected that compiler.
Never reformat with ambient gofmt to repair drift from a different toolchain.

The [CI workflow](.github/workflows/ci.yml) uses the repository Go pin and
automatic selection. The default `make check` uses fixtures for the
golangci-lint version selftest. The pre-commit hook reports new issues since
the parent commit (`HEAD~1`) in packages selected by staged Go files.
It does not cover pre-existing findings,
untouched packages, or pre-existing issues in untouched files of touched packages.
`make lint` is the whole-workspace surface: it lints every module listed in
`go.work`, keeps going after findings, and fails if any module fails.
It is currently red on main; the remaining whole-workspace lint debt is tracked
as a burndown task. See [ADR 0007](docs/adr/0007-diff-scoped-pre-commit-lint.md)
for the scope decision and revision fallbacks.

Because `make lint` is red on main, judge a branch by its **new** findings: lint the
base commit and the branch head with the pinned binary, module by module, and compare
the normalized file-and-message lists. gosec's taint checks (for example G703, path
traversal) need extra care there:

- **They can report different findings from one run to the next.** Lint each side
  several times with a fresh lint cache, and count a head finding as new only when it
  is absent from every base run.
- **They follow data across the whole package, test files included.** An
  `os.Getenv` read in a `_test.go` file can be reported at a file-system call in
  production code that the branch never touched.
- **`filepath.Clean` does not satisfy them; checking a path with `filepath.Rel`
  against a known base does.** When a test has already validated a path, have it use
  that validated value rather than reading the environment again. Don't silence the
  finding with `//nolint`.

### Continuous integration

**Private repository.** The local gate is the verdict. The workflow jobs skip
while the repository is private. Leave Actions run state unqueried and use the
local checks and Git hooks for evidence. The maintainer guide defines the
verification scope for hand-backs, merges and deployment.
[Proportionate verification](docs/maintainer-guide.md#proportionate-verification)

Before publication, stage changes under `core/` or `sdlc-contract/` (or to
the root `LICENSE`), run `make refresh-publication-sums`, and stage `go.sum`.
The pre-commit checksum check and the standalone module guard refuse stale
sums and name that target. `--check-sums` reads local tags only so offline
commits work; `--refresh-sums` also reads `origin`'s tags and refuses when the
required version of a changed nested module is already published, naming the
module, the version and the next version to bump to. Normal checkout commands
resolve the nested modules
locally using the version-specific replacements in `go.work`. After
publication, release a new nested module version when changing the tree used
by the root module, then update the root pin, its matching workspace
replacement version, and the sums. Published versions are immutable.

**Public repository.** The Actions check is required on `main`. Include the
workflow in the publication root commit and enable Actions in the new
repository with `main` as its default branch. The first public push or
visibility change starts the check. Record the first hosted run's URL, commit,
conclusion and elapsed time. Once CI succeeds on the public `main` tip, an
authenticated repository administrator runs this from the public checkout:

```bash
bash .github/scripts/require-ci-check OWNER/PUBLIC-REPO RUN_ID
```

The command looks up the check name and GitHub App from that run, sets branch
protection on a fresh `main`, and prints the verified settings. Reconcile any
existing protection before applying the rule.

The [CI workflow](.github/workflows/ci.yml) owns the triggers, runner,
timeout and cache configuration. Its [gate command](.github/scripts/ci-check)
builds and runs `make check` under a fresh HOME. Hosted CI resolves the
published module requirements. The
[Gitleaks workflow](.github/workflows/gitleaks.yml) scans commits.
The [release workflow](.github/workflows/release.yml) publishes binaries on
matching tag pushes to a public repository. A private tag push is skipped
and the visibility switch does not replay it. The release build uses
`GOWORK=off` and read-only resolution of the published modules.
[Publication runbook](docs/publication-cutover.md)
[Tag-only publication](docs/architecture/host-binary-staleness.md#tag-only-publication-is-intended)

**`make check` is the default whole-tree gate and `make check-full` the deploy gate.**
The default gate runs the live guards on every check. Guard selftest targets and
selected guard-tool suites run when their registered paths change against the
merge-base with the selected base. Local runs default to `origin/main` and CI
uses the event's base. The deploy gate runs all of them. Set
`WEFT_CHECK_BASE_REF` to use a different base. In a clean checkout,
`WEFT_CHECK_BASE_REF=HEAD make check-selection-inventory` shows the zero-delta
selection. A change to `Makefile`, the registry or the selector, or an evaluation
failure, enables all suites. The registry groups rows by `gate`, `package`, and
`test`, with names sorted within each group.
A suite's `paths` trigger it on a change to that path or anything below it; its
optional `package_dirs` trigger it only on a change to a Go package's own files or
its `testdata`, not to packages nested below.

For deploys, the [two-host procedure](docs/architecture/check-shards.md) is an
opt-in equivalent to `make check-full` for a matched, qualified pair. If a shard
host is offline or the split refuses, run `make check-full` on one qualified host.

In a clean checkout, build the staged bundle and run the local gate under a
fresh per-run HOME:

```bash
make build
tools/check-runtime-isolation/run-isolated "$(mktemp -d)/homes.noindex/check" make check
# For deployment
tools/check-runtime-isolation/run-isolated "$(mktemp -d)/homes.noindex/check-full" make check-full
```

The wrapper compares final-state metadata across all of `$HOME/.weft`, skipping
exactly `runtime/workers` before stat and retaining the identity-verified foreign-run
target exclusions. Complete validated foreign-content weft-local cache entries can
also be excluded, with printed proof, **only if the whole observed run has no
own-entry write and no unattributable cache write** (KB bb3495e4). Either kind
retains every cache delta as a finding; an absent/changed tested bundle reference
also disables all cache exclusions. There is no cache allowlist. A detected change fails the check;
an inability to evaluate returns 2; otherwise the command's own exit status passes
through. A run against the invoking account’s real home refuses before command
launch. Preserve evidence from the isolated HOME for any findings.
Content checksums do not authenticate writers: future pruning without own-entry
materialization (including `tools/prune-bundled-cache` and regressed isolation in
its tests), or a leaked test-fixture bundle with a non-tree digest, can be
classified foreign when the guard is clear. Transient or fully restored changes
can escape these before/after snapshots. See
[tools/check-runtime-isolation/README.md](tools/check-runtime-isolation/README.md).

Record the evidence for the commit you mean, not a nearby one: the commit's SHA,
start and end times, and the exit status read from its own file rather than
through a pipe. A run on a branch head certifies a squash-merge commit only when
the two trees are identical
([maintainer-guide.md § Deploying](docs/maintainer-guide.md#deploying-a-release)).

#### Retiring or migrating CI environments

Before removing or renaming a workflow, job, trigger, runner image, or build
matrix, inventory its old names, aliases, config paths, and platform counts.
In the same change:

1. Sweep every non-vendor `*.go` file (including tests and nested modules),
   `Makefile`, `scripts/` when present, and `.githooks/` for those exact strings
   and related CI/environment comments. Also check `internal/scripts/` and docs.
   Read whole comment blocks: a name and its timing rationale may wrap lines.
2. Compare each reference with the remaining `.github/workflows/` configuration
   and its Makefile dependencies. Record every candidate, including false
   positives and generic comments; a keyword match alone is not a defect.
3. For stale references, use `git log --all -S '<old-name>' -- <paths>` and
   `git show` to distinguish a referent that existed and was retired (record
   the deletion date/commit) from one that never matched repository config.
   An empty history search alone does not prove something never existed.
4. Preserve each constraint's purpose. Describe the current mechanism, without
   claiming old measurements apply to the replacement environment. If a bound
   has no reproducible calibration today, say so. Do not change numeric values
   or behavior during this comment cleanup; assess recalibration separately.
5. Include the search scope, patterns, triage, and history evidence in the PR
   so retirement cannot finish with only a prose-document scrub.

This is a review checklist, not a semantic lint guarantee. See the
[recorded decision and sweep](docs/research/learnings-from-corrections.md#ci-retirement-must-include-code-comments).

### Git hooks (local fast feedback)

In addition to CI, weft ships **version-controlled git hooks** in `.githooks/`,
installed by `make hooks`. `make install` does not run it, because installing
the binary must not change the clone's git config.

> `verify-generated` and `verify-bundled-package` now run in CI through
> `check-impl`. The pre-push hook is the faster local copy of the same gate,
> catching drift before it leaves your machine instead of after a CI round-trip.
> **Run `make hooks`** for that feedback plus the pre-commit checks,
> `verify-vendor`, and `lint-core-purity`. See
> [Bundled staging: the drift you can merge](docs/architecture/bundled-plugins.md#bundled-staging-the-drift-you-can-merge)
> for how staged-asset drift can ship a stale binary while source looks correct.

The hooks:

- `.githooks/pre-commit` — fast feedback on staged Go files: the pinned gofmt
  check (`internal/scripts/lint-gofmt` in explicit-file mode, so the same
  formatter `make check` uses, per
  [ADR 0005](docs/adr/0005-canonical-gofmt-toolchain.md)), `go vet`,
  `golangci-lint` (new issues since the parent commit in touched packages;
  pre-existing findings and untouched packages are excluded — use `make lint`
  for the whole workspace, per [ADR 0007](docs/adr/0007-diff-scoped-pre-commit-lint.md)), and a per-file file-length
  check on the staged set. Catches the bloat-causing edit at staged-edit time.
- `.githooks/pre-push` — drift guards before anything reaches the remote:
  - `internal/scripts/guard-old-history` — refuses a push that would put
    pre-publication history (from any pre-publication root) into a repository
    that no longer holds it; it allows everything until the publication cutover.
    Proven by `make guard-old-history-selftest`.
  - `internal/scripts/lint-gofmt` — the same pinned formatter check as
    `make check`, scoped to the Go files changed by the outgoing commits, so a
    commit made before these hooks were installed is still caught. Proven by
    `make verify-hook-gofmt-selftest`
    (`internal/scripts/hook-gofmt-selftest`).
  - `make lint-m0-source-inventory` checks each outgoing head whose commits
    touch a [fingerprinted input](internal/daemon/escalation/testdata/m0-source-inputs.txt).
    Run `make verify-hook-m0-inventory-selftest` to exercise the hook's skip and refusal paths.
  - `make verify-generated` — fails if the committed generated artifacts
    (`*_generated.go`, `plugins/weft-local/schemas/tasks.json`) differ from what
    `make generate` produces in a private snapshot. It also refuses working-tree
    mismatches without overwriting them. Coverage is the union of registered doc-region
    targets and whole-file producer output registrations. Also run by CI (via `check-impl`).
  - `make verify-bundled-package` — fails if `internal/plugin/bundled/staged/`
    or `internal/plugin/bundled/inventory.json` drift from `make stage-bundled-package`.
    Also run by CI (via `check-impl`).
  - `make verify-vendor` — vendor/ vs go.mod (a documented no-op until weft
    adopts vendoring).
  - `make lint-core-purity` — core domain-neutrality guards (see below).
  - `make lint-file-length` — whole-tree `.go` file-length cap (1000 lines for
    production, 1500 for `*_test.go`). The pre-commit's per-file check only
    fires on STAGED files, so a file already over the cap from an earlier
    commit is invisible to it — the NEXT (often unrelated) commit would pay the
    blocked-commit cost. This whole-tree scan closes the blind spot at push
    time. Mirrors `make check`.

#### File-length allowlist (`internal/scripts/file-length-allowlist.txt`)

`make lint-file-length` reads `internal/scripts/file-length-allowlist.txt` (one repo-rooted
path per line, `#` comments allowed) and exempts those files from the cap. The
allowlist exists ONLY so the guard can land green when there are pre-existing
oversize files that are tracked for separate split work — it is NOT a permanent
parking lot.

Two invariants enforce the "monotonic shrink" property:

1. **An allowlisted file that no longer exists (or is no longer scanned) fails
   the guard.** Stale entries get removed.
2. **An allowlisted file that is now AT OR BELOW its cap fails the guard.**
   When a split lands, the allowlist entry MUST be removed in the same PR.

The weft allowlist starts empty (no production code is over the cap as of
v7.18). Any future entry needs a tracking task ID and a removal plan in the PR
that adds it.

### Multi-account GitHub setup (if you use more than one gh account)

If you use the [GitHub CLI](https://cli.github.com/) with more than one account, `git push` may silently authenticate as the wrong account. Symptom: `git push` returns `Repository not found` on a repo that does exist and your active `gh auth status` user has access to.

Root cause: the default macOS git credential helper chain is

```
credential.helper = osxkeychain
credential.helper = !gh auth git-credential
```

`osxkeychain` runs first and may return a cached token for a different GitHub account than the one `gh auth switch` is pointing at. The `gh` helper only runs if `osxkeychain` has nothing — once `osxkeychain` caches a token for `github.com`, it answers for every account.

To force this repo (and any other multi-account repo) to authenticate via the `gh` helper exclusively, run once per clone:

```bash
git config --local credential.https://github.com.helper ""
git config --local --add credential.https://github.com.helper "!gh auth git-credential"
```

The empty value clears any inherited helpers for this URL; the second line adds `gh` as the sole helper. After this, `git push` always uses the account `gh auth switch -u <user>` points at.

Verify the routing:

```bash
echo url=https://github.com/<your-org>/<your-repo>.git | git -C . credential fill
```

The returned `username=` and `password=` should match your current `gh auth status` account.

## Testing

```bash
make test        # Run all unit and integration tests
make test-v      # Run tests with verbose output
make test-race   # Run tests with the race detector
make test-e2e    # Build binary and run end-to-end tests
make test-cover  # Generate a coverage report
make check       # Run vet + test (CI target)
```

### What makes a test trustworthy here

A green suite is not evidence the product works — it is evidence the assertions
you wrote are satisfied. Those are different claims, and weft has shipped real
outages through the gap. Before trusting a test, ask:

- **Would this fail if the behaviour were wrong?** Run the mutation: break the
  production line and confirm *that specific test* goes red, then restore. A
  guard nobody has watched fail is not a proven guard. Run it **especially when
  you're confident** — a surprising mutation result usually means your model of
  the defect is wrong, which is worth more than the confirmation.
- **Does it assert the thing that matters, or a proxy?** Checking that an output
  directory *exists* passes while its 31,000 files are gone. Checking a value is
  *pinned* proves it hasn't drifted, not that it's correct — a contract test once
  asserted a hostname that had never resolved. Assert content, exact values, and
  the specific error message, not merely "it errored."
- **Does it test the seam the bug lives in?** Specs asserting at the
  component→service boundary stayed green for three months while the value went
  out under the wrong query parameter. If a value crosses a boundary, test *at*
  the boundary.
- **Does it mock the thing that's broken?** Substituting the provider under test
  guarantees a pass and proves nothing. A DI wiring bug survived a full green
  suite because every spec injected a mock past it.
- **Is there a happy-path control?** Three passing refusal tests are equally
  consistent with a backend that was never reachable. Include a case that
  succeeds.
- **Did it run?** `--include` filters and skipped specs look identical to passes.
  Check the executed count and durations, not just the summary line.

**Never edit a correct test to match broken behaviour.** If an existing
assertion disagrees with the code, establish which one is wrong before changing
either — weft has had specs that were right and ignored for months, including
one filed as a "flaky test" that was a genuine ordering bug in production.
Making a test tolerant of nondeterminism is how that defect nearly became
permanent.

### Test organization

- **Unit tests** live alongside the code they test (e.g., `internal/service/projects_test.go`).
- **Integration tests** use real SQLite databases in temp directories (e.g., `plugins/weft-local/internal/storage/sqlite/projects_test.go`).
- **E2E tests** in `test/e2e/` run the built binary as a subprocess and exercise both CLI and MCP modes.

### Test gotchas (read before debugging a "works locally, fails in CI")

- **The bundled `weft-local` binary must be staged first.** Daemon, `internal/app`,
  and e2e tests boot the real plugin subprocess from the **gitignored** staged
  binary (`internal/plugin/bundled/staged/weft-local/bin/weft-local`). `make build`
  produces it and `make test` depends on the `stage-bundled-binary` target — but a
  bare `go test ./...` on a clean checkout finds only `weft-local.placeholder`, so
  the host boots with the 6 core tools and no SDLC/storage provider (~40 spurious
  failures: "no active plugin provides component storage", "tool 'projects' not
  found", `TestCoreBootToolCount`). **Verify on a fresh checkout**, not a dev tree
  that happens to have a stale binary.
- **Timing-sensitive packages run serialized.** `internal/app`, `internal/plugin`,
  and `test/e2e` spawn real plugin subprocesses and starve under parallel test
  contention, so `make test` runs them with `-p 1 -parallel 1`. Reproduce a
  suspected flake in isolation (`go test -count=20 -run <Name> ./pkg/`), not under
  a busy `go test ./...`.
- **`verify-generated` never repairs the working tree.** It copies current inputs,
  including uncommitted changes, regenerates privately, and compares both working
  content and `HEAD` with fresh outputs. Review an unexpected working edit before
  explicitly running mutating `make generate`. Doc-region targets derive from
  `.weft/doc-generators.yaml`; whole-file output pathspecs are registered per producer
  under `GENERATED_OUTPUTS.*` in the Makefile. Unregistered outputs are not checked.
  Missing or empty coverage is an evaluation failure. The historical overwrite
  measurement remains in [guard-coverage-map.md](docs/architecture/guard-coverage-map.md).
- **Never bypass the commit hook.** `git commit --no-verify` skips the pinned
  `golangci-lint` run, which the hook is the only thing to execute: `lint` is not
  a `check-impl` prerequisite, so CI never re-runs it on that commit
  ([ADR 0007](docs/adr/0007-diff-scoped-pre-commit-lint.md)). Fix what the hook
  reports instead.
- **A dev-tree green is not a clean-checkout green.** A passing `make check` in a
  long-lived development tree does not prove a fresh checkout passes: a stale
  staged binary there masks a clean-checkout failure. After a packaging, daemon or
  CI-config change, verify in a fresh worktree; when Actions runs, also watch its
  run to completion, because each red run typically reveals only the *next*
  latent failure.

## Architecture Overview

Weft is a **domain-neutral workflow runner**. The host owns the workflow
engine, gate runner, executor framework, plugin transport, and the CLI/MCP
wire surface. SDLC vocabulary (task / release / design / project / epic /
journey / decision / review / knowledge ontology) lives in **plugins**.
After the v8.3-v8.8 domain-extraction train this is the shipped surface,
not aspiration — `make lint-core-purity` enforces it.

```
cmd/weft   ->   internal/cli  +  internal/mcp   ->   plugin transport   ->   plugins/weft-local/  (or an installed plugin)
                pluginproxy       plugin_tool                                  internal/toolhandler/
                                                                               internal/service/
                                                                               internal/storage/sqlite/
                                                                               internal/gates/
```

- **`core/`** -- Domain-free runtime: `core/process`, `core/transition`,
  `core/gate`, `core/executor`, `core/worker`, `core/plugin`. No SDLC types.
- **`cmd/weft`** -- Thin entry point; calls `internal/cli`.
- **`internal/cli/`** + **`internal/cli/pluginproxy/`** -- Cobra root, host
  shims (empty parents for `tasks`, `releases`, `designs`, …), and the
  schema-driven proxy that binds plugin-declared tool actions as cobra
  subcommands.
- **`internal/mcp/`** + **`internal/mcp/plugin_tool.go`** -- JSON-RPC envelope
  and the plugin tool catalog. Hot-reloads on mode flips via
  `notifications/tools/list_changed`.
- **`internal/app/`** -- Composition root: wires plugins, the active bundle,
  the ownership map, and the MCP/CLI surface.
- **`internal/plugin/`** -- Plugin protocol, `ConfigSnapshot`, `Reconcile`,
  owner-aware tools handler.
- **`internal/daemon/`**, **`internal/executor/`**, **`internal/worker/`** -- Daemon loop, executor adapters, worker host surface.
  All domain-free.
- **`internal/config/`** -- Per-project configuration (`.weft/config.json`).
- **`plugins/weft-local/`** -- The default local SDLC plugin. Owns the SDLC
  entity model, services, storage, tool handlers, gates, and review
  primitives (`internal/model/`, `internal/service/`, and
  `internal/storage/sqlite/` inside the plugin directory). It is shipped
  **bundled** inside the host binary as a distribution artifact — **not** an
  in-process privilege. As of v10 P3 the host materializes it to a cache and
  drives it as an ordinary **subprocess over the `core/plugin/transport`
  stdio protocol**, through the same discovery/load path a user-installed
  plugin uses; P3 took the local plugin off the in-process embedded
  transport. See
  [docs/architecture/bundled-plugins.md](docs/architecture/bundled-plugins.md)
  for the bundled-plugin pipeline + precedence and
  [docs/architecture/daemon-stdio-protocol.md](docs/architecture/daemon-stdio-protocol.md)
  for the v10 P4 daemon-over-stdio surface.
- An installed SDLC plugin can supersede the bundled local default via source
  precedence (project > user/installed > embedded > bundled), using the same
  plugin shape with a different storage/review backend.

As of v9.5 the host SDLC infrastructure is gone: the legacy
`internal/model/`, `internal/service/`, and `internal/storage/sqlite/`
trees no longer exist — entities live in the plugin (`plugins/weft-local/`)
and `make lint-core-purity` hard-gates the full host package set listed
above. The plugin-side packages are the only home for SDLC domain types.

See [docs/architecture.md](docs/architecture.md) for the full layered
overview, [docs/architecture/v9-entity-vertical-pattern.md](docs/architecture/v9-entity-vertical-pattern.md)
for the entity-extraction pattern (the reusable playbook used to
move Task / Release / Design / Journey / Epic / Project / Decision out
of the host into the plugin), and
[docs/architecture/domain-extraction-final-state.md](docs/architecture/domain-extraction-final-state.md)
for the final purity inventory + scope and the v8.3-v8.8 domain-extraction
arc.

The v9-entity-extraction train (v9.0 → v9.5) closed every transitional
host shim. The generic-runner contract is locked: the walking-skeleton
target of an OSS-publishable domain-neutral weft is met as of v9.5. New
features that need plugin awareness must go through neutral provider
seams (resource providers, gate runners, hook adapters), not direct
host-side plugin imports outside the composition-root carve-out
documented below.

## Core domain neutrality

`core/`, `cmd/weft`, and the generic host packages (the set is listed in one place, [`tools/lint-core-purity/host-scan-dirs.txt`](tools/lint-core-purity/host-scan-dirs.txt), which both purity guards read; it is not repeated here so it cannot drift) are the domain-free runtime that orchestrates plugins. They own process state machines, the executor framework, the gate execution shell, the worker loop, the plugin transport, the auth boundary, generic configuration, installer/runtime plumbing, provenance, and worker host surfaces — but they do NOT own anything SDLC-shaped (review concepts, HITL action classes, LLM-cost accounting, workflow contracts, or plugin implementation types). Those concerns live in plugins. The v6.9 P1-P8 refactoring sequence systematically extracted them; the guards documented here prevent re-introduction.

SDLC plugins consume the canonical SDLC contract from `wefthq.dev/weft/sdlc-contract` as of v7.2 P5z, rather than each maintaining its own copy of the four lifecycle YAMLs, so gate registrations and state vocabularies match across plugins. See [docs/plugin-equivalence.md](docs/plugin-equivalence.md) for the equivalence contract.

`make lint-core-purity` runs two checks:

1. **Import boundary** (`internal/scripts/lint-core-purity-imports`):
   - No file in the repo may import `wefthq.dev/weft/internal/gate`. That package was deleted in v6.9 P7. Use `core/gate` instead.
   - No production file under the generic host package set may import any `wefthq.dev/weft/plugins/` package. Core orchestrates plugins through ownership routing; it must not depend on plugin implementations.
   - No production file under the generic host package set may import `wefthq.dev/weft/sdlc-contract`. The SDLC contract is consumed by SDLC plugins, not by the generic runner.
   - The no-exemption hard-fail package set is the subset named by `hardFailNoExemptionDirs` in [`tools/lint-core-purity/cli_report.go`](tools/lint-core-purity/cli_report.go) (mirrored by `hard_fail_no_exemption_dirs` in the shell guard and kept equal by `TestPending_HardFailDirs_GoShellParity`). In these packages, plugin implementation imports, SDLC-domain imports, and `sdlc-contract` imports fail even if a matching allowlist entry or `purity-allow:` marker is present.

2. **AST walker** (`tools/lint-core-purity`): walks every directory in `tools/lint-core-purity/host-scan-dirs.txt`, minus the explicitly reasoned exclusions in `astGateExcludedDirs` (`tools/lint-core-purity/cli_report.go`), and flags:
   - **Forbidden imports** in production files: plugin implementation packages, `sdlc-contract`, legacy domain packages (`internal/model`, `internal/storage`, `internal/service`, `internal/review`), and the deleted `internal/gate` path.
   - **Forbidden struct field names**: `OutOfScopeConcerns`, `InScopeSummary` (SDLC review jargon); `ActionClass`, `RequestEscalation` (HITL fields extracted in P5); `PromptTokens`, `CompletionTokens`, `CostUSD` (LLM-cost shape extracted in P5). Excluded from `_test.go` files because tests legitimately use these names in fixtures and fakes.
   - **Forbidden top-level constant/var literals**: the strings `"AUTO_FIX"`, `"HUMAN_DECISION"`. These labels still appear inside function bodies in `core/worker/` because that is the worker's contract with plugins (the plugin produces the label, core compares against it at switch sites). Top-level typed constants would re-introduce the symbol that v6.9 P5 deleted.
   - **Forbidden production process symbols**: top-level SDLC process/gate/precondition literals such as `"software-engineering"`, `"acceptance_check"`, `"approved_design_if_required"`, plus SDLC-shaped identifiers such as `DefaultProcessName`, `RegisterSDLCPreconditions`, and local gate runner types.
   - **Forbidden provider wire vocabulary**: provider-owned JSON tags and semantic strings/comments such as `project_data`, `submitted_files`, `file_content`, `gate_hydration_mode`, `review-service`, cloud collaboration-finding projections, and v7.1 compound BFF/review-result tokens (`review_progress`, `review_started`, `review_completed`, `stage_progress`, `stage_output`, `provider_progress`, `provider_metrics`, `corrected_finding`, `original_finding`, `finding_hash`, `finding_category`, `finding_severity`, `finding_summary`, `finding_type`, `review_output`, `review_summary`, `review_checklist`, `overall_assessment`, `plan_quality_assessment`, `manual_review_required`, `bypassed_tools`, `why_not_a_finding`). Provider plugins own those protocol details; neutral bare terms such as `stage`, `finding`, `provider`, and `review` are allowed.
   - **Forbidden provider/cloud vocabulary**: provider- and cloud-platform tokens (`C2`, `BFF`, `GCS`, `Cloud Run`, `cloud-worker`, `patch_policy`, `delegated-token`, and close variants) that name a provider/cloud implementation detail core must route to but never own. These are enforced in two planes by collateral risk. **Ownership vectors** (top-level identifiers, struct field names, JSON tags) reject ALL of these tokens — a `type C2Client`, a `CloudWorker` field, `json:"bff_url"`, or `json:"patch_policy"` means core OWNS the concept and is a leak. **Prose** (string literals + comments) rejects only the two unambiguous GCP product proper-nouns `gcs` and `Cloud Run`. `C2`, `BFF`, and `cloud-worker` are deliberately NOT enforced in prose: core legitimately documents the provider boundary it routes to ("core no longer holds a C2 client", "route through the BFF dashboard", "dispatch to local or cloud workers"), so banning them in free text would penalize neutrality documentation rather than catch a leak. Bare `tenant` is also neutral (an optional `auth.Session` primitive); the provider-specific tenant compounds (`TenantID`, `TenantMemberships`, `TenantResolver`) are caught by the forbidden-field-name list above.
   - **LLM-cost Usage shape**: a struct named `Usage` containing any of `PromptTokens` / `CompletionTokens` / `CostUSD` fields. Catches the v6.9 P5 extraction even when re-introduced under different field names.

### Dry-run / report mode

`go run ./tools/lint-core-purity -mode=report -scope=full-host -format=markdown` scans the hard-gate set plus the extraction-target packages named by `extractionTargetScanDirs` in [`tools/lint-core-purity/cli_report.go`](tools/lint-core-purity/cli_report.go); that symbol is the single source, so the list is not repeated here and cannot drift. Report mode writes findings to stdout, exits 0, emits all violations regardless of allowlist filtering, and marks allowlisted rows so reviewers can see the current exemption surface.

Run the report ad hoc — it is a working tool, not a committed artifact:

```bash
go run ./tools/lint-core-purity -mode=report -scope=full-host -format=markdown
```

After v8.8 the hard gate is enforced (`make lint-core-purity` blocks any new violations across the full host package set listed under [Core domain neutrality](#core-domain-neutrality)). The report mode exists for two purposes: inspecting which extraction-target packages still carry domain imports (the set the next extraction train will close), and producing per-PR evidence when changing the hard-gate scope or allowlist. See [docs/architecture/domain-extraction-final-state.md](docs/architecture/domain-extraction-final-state.md) for the standing inventory at v8.8 close and the per-package extraction plan.

### Allowlist marker

A line containing `// purity-allow:<short-reason>` is exempt from the guard. The reason must be non-empty. There are two forms:

1. **Inline marker** — a `// purity-allow:<class>:<reason>` comment ABOVE an import in a source file. Used for low-volume, file-local exemptions where surfacing the trade-off in PR diffs is most valuable.
2. **Per-line allowlist file** — entries in `tools/lint-core-purity/testdata/allowlist-internal-<package>.txt` of the form `<file>:<line>:<import_path> # KEEP-PERMANENT-<CLASS>: <reason>`. Used for high-volume, package-scoped exemptions where inline markers would noise up the source.

These exemption forms are ignored for plugin implementation imports, SDLC-domain imports, and `sdlc-contract` imports in the hard-fail package set listed above.

#### Permanent allowlist classes (post-v9.5)

After the v9.5 Phase E lockdown the only allowlist tag prefix recognized is `KEEP-PERMANENT-*`. Two classes exist by architectural design — they are NOT transitional debt awaiting removal:

- **`KEEP-PERMANENT-COMPOSITION`** — composition-root plugin imports. The class still parses, but the services-track exit gate (`tools/lint-core-purity/exit_gate.go`) forbids it on the production code of `internal/app/`, `internal/cli/`, `internal/mcp/` and `internal/pluginruntime/`, and their allowlists (`allowlist-internal-app.txt`, `allowlist-internal-cli.txt`, `allowlist-internal-mcp.txt`, `allowlist-internal-pluginruntime.txt`) are empty: production host code imports no plugin package.
- **`KEEP-PERMANENT-TEST-FIXTURE`** — test-only allowances such as `internal/servicetest`, which authors canonical plugin review DTOs and converts them to neutral results. Tracked in `allowlist-internal-servicetest.txt`.

(A third class, `KEEP-PERMANENT-SYNC-COMPOSITION`, covered the dev-test sync engine at `internal/sync/`. It was abolished when that engine was retired in favor of the export/import data-portability flow — `internal/sync/` and `allowlist-internal-sync.txt` no longer exist, and the exit gate now rejects the tag as a hard parse error.)

Other surviving inline markers (engine telemetry, generic executor wire fields, test-only plugin registration):

- `core/executor/runtime_metrics.go` — `ProviderMetrics` carries provider-reported token counts (engine telemetry, not cost). Marked `provider-telemetry-token-counts-not-cost-shape`.
- `core/executor/checkpoint.go` and `core/executor/runtime.go` — generic executor checkpoint/result wire fields that predate the v7.1 provider vocabulary guard. Marked `generic-gate-checkpoint-wire-field` and `generic-executor-provider-telemetry`.
- `core/worker/plugin_registration_test.go` — test-only registration of the local SDLC plugin's workflows. Marked `test-only-default-plugin-wiring`.

Provider/cloud vocabulary inline markers (three classes, all reviewer-visible in the diff):
- `provider-cloud-wire` — a genuinely neutral / back-compat wire field whose name happens to carry a provider/cloud token but whose semantics are generic. `core/executor/runtime.go` `PatchPolicy` (`json:"patch_policy"`) is the neutral patch-evidence execution-contract discriminator; the provider patch-upload payload itself moved behind the plugin.
- `provider-cloud-deferred` — a sanctioned residual whose removal is tracked in the backlog (cite the task). `internal/daemon/daemonproto/worker.go` `DelegatedToken` (`json:"delegated_token"`, back-compat tag mapping to the neutral in-memory `TaskToken`) and `internal/authconfig/auth_runtime_config.go` `C2URL` / `AuthC2BaseURL` (the C2 base-URL resolver left by the task-watch extraction) are both tracked for removal in the host cloud-worker-vocabulary backlog.
- `provider-cloud-boundary-doc` — a comment that names the external GCP runtime/object-store the host integrates with (boundary documentation, not core-owned semantics). Used on the `GCS` / `Cloud Run` prose in `internal/mcp/daemon_result.go`, `internal/mcp/daemon_workers.go`, and `core/worker/workspace_profile.go`.

(The v6.9 P6 deprecation shim at `core/gates/code/` — previously listed here under `v6.9-P6-deprecation-shim*` — was deleted in v6.9.x P6.2 once dependent plugins cut their vendored imports over to `plugins/weft-local/gates/code/`.)

When you add a new exemption — whether inline marker or per-line entry — it appears in the PR diff and reviewers see the trade-off explicitly. Silent allowlists are not possible.

### Phase E lockdown doctrine (v9.5+)

The v9.5 release froze the import-graph contract. **Adding new `MIGRATE-V<N>-*` style tags is FORBIDDEN.** All transitional `MIGRATE-V<N>` allowlist entries were drained at v9.5 (either the underlying import was deleted, or the entry was re-tagged to a `KEEP-PERMANENT-*` class with explicit architectural rationale). The only valid additions to any allowlist file going forward are `KEEP-PERMANENT-*` entries, and they require:

1. A short class name (`COMPOSITION`, `TEST-FIXTURE`, or — for a genuinely new architectural category — a new class introduced in the same PR that updates this section).
2. A non-empty `<reason>` explaining why the import is permanent by design, not transitional.
3. PR-level review sign-off — `KEEP-PERMANENT-*` is an architectural commitment, not a parking lot.

A `KEEP-PERMANENT-*` entry is the signal that "this import lives here forever, and the contract is intentional". If the right answer is "this should eventually move out", do the move now or do not add the entry. The v6.9 → v9.5 extraction trains exist because once a transitional tag lands, it tends to ossify.

### OSS contributor onboarding

If you are adding a new feature that requires plugin awareness (e.g. a new SDLC entity, gate, or capability), prefer using the **neutral provider seams**:

- **Resource providers** — the plugin owns its data and exposes it through `core/`-level resource interfaces. The host does not import plugin storage or model packages.
- **Gate runners** — register gates through `core/gate`'s runner interface; the gate body lives in the plugin.
- **Hook adapters** — wire plugin behavior through the executor and worker hook surfaces in `internal/executor` / `internal/worker`, both of which are domain-neutral.

Production host code imports no plugin package; only test files may, under `KEEP-PERMANENT-TEST-FIXTURE`. **A direct plugin import in production host code fails `make lint-core-purity`.**

If you find yourself wanting to reach into a plugin package from a non-composition layer, that is a design signal: the right move is to widen a neutral provider seam, not to add an allowlist exemption.

### Why these specific tokens

`TaskID`, `Severity`, `Findings`, `Disposition`, `Score`, `MeanScore` and similar names appear in core today as legitimate generic primitives — gate analysis paper terminology, runtime escalation events, neutral task identifiers. They are NOT in the blocklist. The blocklist contains tokens that genuinely no longer appear in core after v6.9 P1-P7. Treat the blocklist as illustrative rather than exhaustive: the goal is to make the SDLC re-leak structurally visible at PR time, not to enumerate every possible bad pattern. Reviewers must apply judgment for shapes the walker cannot detect.

### Running locally

```bash
make lint-core-purity   # runs both guards
make check              # runs vet + lifecycle parity + core purity + tests
go test -count=1 ./tools/lint-core-purity/...   # unit-tests the walker
# Regenerate the live dry-run report:
go run ./tools/lint-core-purity -mode=report -scope=full-host -format=markdown > /tmp/dry-run.md
```

The guard runs locally via `.githooks/pre-push` (installed by `make hooks`) and
through `make check`. Until the repository is public there is no CI; see
[§ Continuous integration](#continuous-integration).

## Plugin development iteration loop

If you are iterating on a weft plugin and want to pick up your changes in the running Claude Code MCP session without restarting Claude Code:

1. `weft plugin install <path-to-plugin-source> --force` — when the source dir has `go.mod` + `cmd/<plugin-name>/main.go`, the installer runs `go build` first and copies the new binary into the install target.
2. From inside Claude Code, call `mcp__weft__config action=reload_plugin name=<name>` — this respawns the plugin's stdio child in-host and emits `notifications/tools/list_changed` so the new tool catalog reaches the client without a session restart.

Full loop documentation, including the known Claude Code-side gap where `/mcp reconnect` does not refresh the deferred-tool registry, is in [docs/plugin-dev.md](docs/plugin-dev.md).

When migrating an existing core CLI command group through the generic plugin
proxy (the v8.6 pattern: `internal/cli/pluginproxy/` + plugin-owned tool
handlers), follow [docs/specs/v8.6-plugin-command-migration.md](docs/specs/v8.6-plugin-command-migration.md).
That guide is the source of truth for routing shape, schema flattening, OODA
error envelopes, the required test suite, the generic-core-knowledge vs
plugin-owned-domain-ontology boundary, and the per-command migration
checklist.

## Submitting Changes

1. Fork the repository and create a feature branch from `main`.
2. Make your changes with tests.
3. Ensure `make check` passes.
4. Use [conventional commit](https://www.conventionalcommits.org/) messages: `type(scope): message` (e.g., `feat(cli): add status filter to list command`).
5. Submit a pull request with a clear description of the change.

### Pull request guidelines

For changes addressing foreseeable mistakes, follow
[mistake-proofing with poka-yoke](docs/architecture/mistake-proofing.md): name the
first harmful effect, the owning boundary and the evidence that proves it was
prevented. Keep detection and agent advice distinct from runtime enforcement.

- Keep PRs focused on a single change.
- Include tests for new functionality.
- Update documentation if behavior changes.
- Ensure all CI checks pass before requesting review.
- Link related issues in the PR description.

## Code Style

- Follow standard Go conventions (`gofmt`, `go vet`).
- Use `golangci-lint` for additional checks.
- Write tests before implementation when practical.

## License

By contributing to weft, you agree that your contributions will be licensed under the [Apache License 2.0](LICENSE).
