# Guard proof inventory

What this document is for: `make check` runs a large set of enforcing targets
("guards") that can refuse a change. A green run is only as trustworthy as the
extent to which *something has watched that guard refuse*. This document records,
per guard, what actually proves the guard works — so a reader can tell a guard
whose refusal has been observed from one whose refusal has merely been assumed.

A guard's green is interpretable **only** to the extent something has mutated the
guarded property and seen the guard refuse. Passing on today's tree proves
nothing about the guard: today's tree may simply satisfy it, or the guard may be
incapable of refusing at all.

## The standard — three tiers

- **Tier A — target-level proof.** A synthetic violating input is fed to the guard
  *as `make` invokes it* (its own `<guard>-selftest` target, or an equivalent
  harness), and the target's nonzero exit is asserted, along with a message that
  names the violation. This is the only tier that proves the target's wiring.
- **Tier B — unit-level proof only.** A Go test mutates an input and asserts the
  guard's library/scanner refuses, but nothing has ever watched the *target*
  refuse. The target could be wired to `true`, dropped from `check-impl`, or
  select zero tests, and the unit proof would still be green.
- **Tier C — unproven.** Nothing constructs a violating input and asserts a
  refusal. The guard may be inert.

The [AW capstone](aw-capstone-what-our-guards-observe.md#proof-defects-and-the-delta-that-actually-shipped) distinguishes persistent target-wiring proof from shared-script proof and one-off target observations.

## The instrument

To derive the guard set from the `Makefile`, start from the non-`*-selftest`
entries of `CHECK_IMPL_GATES`, add the other `verify-*` and `lint-*` targets
declared in `.PHONY`, and drop
targets that cannot refuse (`vet`, `test`, `test-integration`, `parity-suite`,
`check-modules`, `print-*`, `inventory-*`, `generate-*`, `*`-report, and the
`check` lock wrapper). Each candidate is then classified by *reading* whether
something mutates the guarded property and asserts refusal. A reader re-derives
the same set with these queries.

```sh
make -s check-shard-inventory           # gates= shows the full roster
grep -n '^\.PHONY:' Makefile             # the verify-*/lint-* targets
grep -n '^<guard>-selftest:' Makefile    # who has a target-level harness
```

The default gate runs the live guards other than the deploy-only gates in
`CHECK_FULL_ONLY_GATES`. Selftest targets and designated guard-tool test suites
follow their registered path triggers in `tools/check-selection/suites.json`.
`make check-full` runs every proof. Use
`WEFT_CHECK_BASE_REF=HEAD make check-selection-inventory` in a clean checkout to
inspect omissions without running the gate. An unregistered selftest runs in
every gate unless it is deploy-only. The selector tests verify that the live Go
guard filters resolve to existing tests.

A grep for "`<guard>-selftest` exists" or "`<guard>` is mentioned in a `_test.go`"
is **not** this instrument: both conflate a *mention* with a *proof*. Two measured
counterexamples:

- The only `_test.go` containing the string `verify-bundled-package` is a
  doc-anchor test that asserts a docs page lists that command. It proves a string
  exists in prose, not that the guard refuses anything.
- The real mutation proof for `verify-doc-regions` lives in the docregions
  package tests and does not contain the target's name at all, so a
  name-mention search misses the strongest Tier B evidence in the tree.

Reading is required because the two error directions have different fixes: a
name-mention search reports a *false positive* when it finds a doc-anchor (the
guard reads as proven when it is not), and a *false negative* when the proof does
not carry the target's name (a proven guard reads as unproven).

## Per-guard table

Tiers are derived, not counted here: read the guard list from the `Makefile` as
described above and confirm each classification by opening the named proof.

| guard | tier | what proves it |
|---|---|---|
| `check-workflow-visibility` | **Script proof** | `check-workflow-visibility-selftest` drives the live YAML checker on temporary workflow copies. Removing each job's visibility guard returns 1 and identifies the missing condition. Restoring the condition returns 0. A missing workflow input returns 2. |
| `verify-test-worker-keychain` and the worker receipt mode | **B for the focused Go guard. Synthetic wiring coverage for plain and split check.** | The worker package tests drive guarded Set, Get and Delete with an injected backend. The host-build source guard rejects an unowned build in a disposable source copy, and the inertness test uses a recording overlay in a plain host. The observer subprocess tests distinguish an empty receipt, a recorded attempt, invalid evidence and an ordinary command failure. The split tests exercise the real wrapper with a harmless Make stand-in that records a Set on the probe account and exits 0. Both main phases and shard 0's finish refuse, and combine requires valid zero guard status. The plain recipe trace compares both lock branches with the split wrapper and the child receipt environment. Focused target-level refusal calls for a separate proof-tagged mutation of the TestMain off setting through the real Make target. These proofs cover receipt-visible attempts at the shared guard. The separate macOS worker and probe metadata observations are endpoint evidence. |
| `lint-mirror-doc-links` | **A for the lint target and both mirror prefixes** | `lint-mirror-doc-links-selftest` runs the real Make target on a disposable fixture with a fresh HOME per run. It observes a clean pass, a refusal naming a broken link in the embedded mirror, a separate refusal naming a broken link in the staged mirror, then a restored pass. The selftest exercises the lint target directly. |
| `verify-generated` | **A for the target and registered output selection** | `verify-generated-selftest` retains backend isolation controls and also copies the current repository inputs, prepares a valid generated baseline in a private Git repository, and invokes the real `make verify-generated` target. It asserts a clean pass; a whole-file working edit refused with unchanged bytes; a generator input edit refused; and a newly registered region absent from whole-file metadata refused when stale. The two working edits share one target invocation, with each filename independently required in its refusal. The input edit runs separately. Each group restores and verifies exact saved bytes and an unchanged Git diff; one final target invocation must pass on the restored baseline. Empty/malformed scope and query failures are covered separately by unit/CLI tests. Unregistered whole-file producers and the semantics of generated prose remain outside this proof. |
| `verify-bundled-package` | **Comparison proof; not A** | `verify-bundled-package-selftest`: `A1 (content drift)`, `A2 (inventory mismatch)`, `A3 (over cap)`, `A4 (missing manifest entry)`, `A5 (no binary)`, `A6a (malformed aggregate)`, `A6b (malformed cap)`, `A6b2 (zero cap)`, `A8 (inventory missing .entries)`, `A9 (inventory .entries is null)`, `A11`/`A11b (unparseable inventory)` refuse with exit exactly 1; `A10 (operational failure is not a finding)` and `A12 (jq not on PATH)` refuse with exit 2; `A7 (positive control)` exits 0. Each refusal branch is neutered by a mutant only its own arm catches. The selftest calls `internal/scripts/verify-bundled-compare` directly on synthetic trees, inventories and caps; it does not invoke the target or its real staging/input population, cap lookup and binary exclusion. This proves comparison discrimination, not target wiring; see the [capstone correction](aw-capstone-what-our-guards-observe.md#proof-defects-and-the-delta-that-actually-shipped). |
| `lint-wire-payload-shape` (+ name/usage/violation/protocolerror) | A | its `<guard>-selftest` targets feed violating inputs to the real guard and assert refusal. |
| `lint-gofmt` | **A for the whole-tree guard and for the hook wiring** | `lint-gofmt-selftest` feeds an intentionally unformatted file to the real guard and asserts a nonzero exit naming the offender. `verify-hook-gofmt-selftest` drives the real `.githooks/pre-commit` and `.githooks/pre-push` in a fixture repository carrying the real toolchain pin and running the real `internal/scripts/lint-gofmt` and gofmt: it asserts each hook refuses a misformatted staged/outgoing Go file with a refusal naming the file and a sanctioned fix, and passes once the file is formatted, covering the staged set and an outgoing-commit set (including a new ref). Unrelated hook checks are stubbed, so it does not exercise a real `golangci-lint` run or the other pre-push drift guards. |
| `lint-file-length`, `lint-docs-identifiers`, `lint-docs-vocab`, `lint-skill-topics` | A | each has a multi-step `<guard>-selftest` recipe that constructs a violating input and asserts the guard refuses. Target wiring for these guards was not re-audited in the release that corrected the rows below. |
| `guard-old-history` (pre-push hook) | A | `guard-old-history-selftest` drives the real script over fixture repositories for every decision-table row (deletion, shallow clone, old root absent, new-root commit, empty remote, remote main missing locally, pre-cut remote, old branch/tag into a post-cut remote, unreadable object name), evaluated per pre-publication root: it builds two fixture histories (one per root) and asserts refusal of each root's ancestry into a remote without that history, naming the matching root, plus allow for ancestry from neither. Removing the row-4 or row-7 refusal, or dropping a root from the list, makes it fail. It proves the script; the hook wiring (stdin captured once, guard run first) is exercised by every real push. |
| `publication-cut` | A | `publication-cut-selftest` drives the real script on fixture repositories under a temp directory, with gitleaks replaced by a stub through `WEFT_PUBLICATION_CUT_GITLEAKS`, so the rehearsal is hermetic and no network is needed. It asserts the happy path (exit 0, one parentless R, the fixed author/committer, `tree(R) == tree(P)`, and the old-history guard refusing P's ancestry), every refusal (URL, scp-style, non-bare and already-non-empty targets, an unresolvable commit) exits 2 with the target refs unchanged, a gitleaks finding exits 1 and a scanner failure exits 2, and the private-name control refusal exits 2 while a term in P's tree exits 1 without printing the term. Removing check c or check e (the identity and reachability evidence lines) makes the selftest fail. It proves the script and its target wiring; the real gitleaks scan and the real pre-push hook on the cut are exercised only in production use. |
| `lint-oss-product-refs` | A | `lint-oss-product-refs-selftest` injects a Markdown and a Go offender at temp paths, asserts exit exactly 1 naming both files, then runs package tests (each term fires, product names in every text file, descriptive phrases in Markdown only, dated records scanned, neutral wording survives, staged copies scanned, vacuous scan exits 2, committed tree clean). |
| `lint-comment-id-leak` | A | `lint-comment-id-leak-selftest` injects a JSON offender through `LINT_COMMENT_ID_LEAK_EXTRA_FILES` into a built guard binary, asserts exit exactly 1 naming the file (the whole-tree ID rule), then runs package tests (comment rule, threshold, adjacent IDs, hex and fraction skips, exact-pair exemptions, vacuous scan). |
| `lint-test-history` | A | `lint-test-history-selftest` builds the guard, runs it against a fixed-commit archive and a bundled build skip in a throwaway repository, and requires exit 1 naming both files. Package tests cover literal and constant commit references, history-conditioned skips, build remedies in skip arguments, scope exclusions, and unrelated skips. |
| `lint-daemon-method-consts`, `lint-table-ownership`, `lint-sql-offset`, `lint-order-by-tiebreak`, `lint-timefmt`, `lint-core-vocab`, `lint-wire-detail-leak` | **B** | each `<guard>-selftest` recipe is the single line `go test -count=1 ./tools/<guard>`: a unit test of the lint package, not the target. It proves the scanner refuses; nothing watches the target refuse. *(Corrected: this row previously grouped these with the formatter/doc guards above as Tier A.)* |
| `lint-core-purity` | **B** | the make target runs two layers, each with its own proof. The tool layer has `lint-core-purity-host-test-selftest` (`go test -count=1 ./tools/lint-core-purity -run '^TestHostTestEnforce_'`) -- package tests that seed a forbidden import and assert the enforce-mode exit; that proves the tool, not the make target. The shell layer (`internal/scripts/lint-core-purity-imports`) is proven by `go test ./internal/scripts -run TestPurityGuard_Arms` (run by `make test`, not by a `-selftest` target): it copies the real script into synthetic repositories and asserts exit 1 with the boundary message for plugin, sdlc-contract and deleted-gate imports, exit 2 naming go.mod when the module path cannot be derived, exit 0 on a clean tree, from the repository root and from a subdirectory, and a non-weft module path to prove the path is derived; that proves the shell layer, not the make target. *(Corrected: previously listed as Tier A.)* |
| `verify-linux-crosscompile` | A | `verify-linux-crosscompile-selftest` drives the real Make target with an overridden package list and directory in a throwaway module. It asserts nonzero refusal naming the offender for both the Linux build and test-compile legs, and a `go test -c` failure message for the latter. Clean code and a Darwin-only compile error pass. The default package selection was proven by one-time real-package mutations recorded with this change, not persistently by the selftest. |
| `verify-windows-test-vet` | A | Vets Windows production and test source in every module enumerated from `go.work`, and builds and links production packages in each module for every Windows architecture in the release platform list with CGO disabled. `verify-windows-test-vet-selftest` drives the real Make target in a temporary workspace. It requires refusal for a main package whose entry point is excluded on Windows and for a Windows-only test-file compile error planted in each module in turn. It checks the expected diagnostic and explicit statuses for every module. Clean and restored workspaces pass. The live target runs in both gates, and the selftest follows its registered paths in `check-impl`. |
| `verify-ineffassign` | A | `verify-ineffassign-selftest` drives the real Make target in a temporary three-module workspace with the pinned linter. It plants a separate Darwin, Linux and Windows finding, checks that only the affected platform and module report the finding, and requires positive package counts on the clean and restored matrices. The gate uses a private cache per GOOS because v2.14.0 can reuse findings across platforms. Empty packages, a missing module and a pin without a checksum each cause the Make target to refuse. The script also returns exit 2 when given a missing binary. Both targets run in `make check-full`. |
| `verify-module-selfcontained` | A | `verify-module-selfcontained-selftest` builds the guard binary and runs it on synthetic workspaces (needed because `make` flattens recipe failures to exit 2). **Bounded scope:** it proves per-module BUILD+VET dependency resolution under `GOWORK=off` and does NOT prove a module is independently TESTABLE — `go build`/`go vet` never run a test binary, so a test that reads a file outside its own module's tree, or one that Skips when a sibling tree is absent (a skipped test is not a passing test), passes this guard. Its own header and OK line say so. |
| `verify-golangci-lint-version` | **A for checksum-verified pinned resolution and the installed-version comparison** | `verify-golangci-lint-version-selftest` drives the REAL `.githooks/pre-commit` through a make shim and proves, in prose: refusal of failed, empty and malformed pin lookups; that a staged-Go fixture reaches the lint step and selects the verified pinned install (checksum-keyed directory plus receipt) while a different binary sits earlier on PATH; that a PATH binary with no pinned install is never run (the hook skips as absent); and that absence of a binary everywhere keeps the ADR 0006 skip-with-message. It also drives `make install-golangci-lint` with empty and malformed pins, proving a non-zero exit and that NO `golangci-lint-*` directory is created, and with a stub `go`, proving the install lands in the checksum-keyed directory with a receipt; and drives **this target itself** through `make` with fake binaries, proving the verified install passes while a PATH binary with no pinned install, a tampered install and an invalid-pin override are refused. `TestLintBin*` in `internal/scripts` prove the helper's refusals directly, including an install whose downloaded module sum differs from `internal/scripts/golangci-lint.sum`, a linter whose receipt records a build Go older than the repository toolchain (or none), and a rebuild whose build Go is still older. Case names are deliberately not copied here — they drift; read the selftest. What it still does not prove: a real linter run's findings (the fakes exit 0) and whole-workspace `make lint`. |
| `verify-golangci-lint-config` | **A for offline real-binary validation and both consumer refusals** | `TestGolangciConfigOffline` resolves the pinned binary through the shared path helper, blocks proxies, accepts the real config and rejects an unknown key. `TestGolangciConfigConsumers` drives the real Make target and copied pre-commit hook with that binary and requires their config-validation refusal before analyzers. Both use `golangci-config-verify`; replacing its verification with a no-op makes the negative controls fail. Missing pinned binaries are explicitly skipped, so a skip supplies no validation evidence. The test does not claim to exhaust the embedded schema. |
| `lint-pending-purity` | **B** | its tests are its implementation and stage a synthetic offending tree, but nothing watches the *target* refuse — see the residual hazard below. |
| `verify-doc-regions` | **B** | package tests mutate the generator source, assert `ExitPolicy` + a `stale_region` finding, assert verify wrote nothing, then revert and assert `ExitCurrent`. What the target itself adds: `verify-doc-regions-selftest` builds the entrypoint, runs it with `cwd` set to a synthetic fixture, and asserts the entrypoint's own exit code and refusal code for a deterministic generator (rc 0), a nondeterministic one (rc 1 naming `nondeterministic_generator`), and an empty registry (rc 1 naming `empty_generator_registry`). Still unproven: that `make -j` orders it after the pre-flight (read the goal-scoped order-only rule in the `Makefile`). |
| `verify-vendor` | **C** | see "Remaining unproven" below. |
| `check-build-toolchain` | A | `check-build-toolchain-selftest`: `arm 1 (refusal)` puts a `go` shim first on PATH answering `go env GOVERSION` with a fake version, asserting exit exactly 2 and that the refusal names BOTH the fake build Go and the real pin plus the `CONTRIBUTING.md` remedy; `arm 2 (positive control)` uses a shim reporting the pin and asserts exit 0, so it proves discrimination rather than merely that the guard can fail. The selftest drives the script the target invokes, not a copy. It proves the comparison refuses, not that `make -j` orders `vet` after it — that is the goal-scoped order-only rule in the `Makefile`, read there rather than assumed. |
| `go-cache-trim-preflight` (not a guard: it prepares the gate) | **A for ordering; behavioural tests for the trim** | `TestGoCacheTrimPreflightOrdersEveryToolchainGate` in `internal/scripts/go_cache_trim_test.go` reads `make -pq check-full-impl` and requires every target in `CHECK_IMPL_GATES` and `TRANSITIVE_GO_TOOLCHAIN_GATES` to order after the preflight, and requires that `make build` does not. `TestGoCacheTrimPreflightOrderingMutation` drops the prerequisite from `vet` in a copied Makefile and requires the check to name `vet`. `TestGoCacheTrimPreflightRefreshesStaleStamp` and `...SkipsFreshStamp` run the real script against a scratch `GOCACHE`: a 21 h and a 30 h stamp are refreshed with the duration logged, a 1 h stamp is left untouched with no build run. Not proven: that the go command's trim itself is fast or slow on a given host; the preflight only moves it out of the timed gates. |

## Current coverage and historical omission finding

As of the 2026-10-17 coverage change, selection is the sorted union of validated
`.weft/doc-generators.yaml` targets and whole-file `GENERATED_OUTPUTS.*`
registrations keyed by producing Make target. The registry owner supplies targets
through its read-only `list-targets` CLI. The verifier refuses empty or failed
queries and requires snapshot coverage to match the initial selection. It checks
working content and `HEAD` against generation in a private copy; it never repairs
the tree it observes. Explicit `make generate` remains mutating.

Whole-file producer registration is still an authoring obligation. A completely
unregistered output remains outside this guard; a green result does not establish
that every possible generator has been registered. Region targets no longer need
a second manual registration.

## Finding: `verify-generated` is blind outside `GENERATED_PATHS`

The following finding and old arm descriptions record the pre-coverage-derivation
implementation. They are historical evidence, not a description of current wiring.
The earlier inventory row described eight shell comparison arms; the snapshot
backend subsequently replaced those arms, and the current target proof is named
in the table above.


`verify-generated` compares **exactly** the paths in the `GENERATED_PATHS` list
(`Makefile`). A generated artifact that is not in that list is invisible to it,
even when the file is plainly modified.

Reproduction: add a registered doc-region generator whose target is outside
`GENERATED_PATHS`, then leave its region body stale. `git status` shows the
document modified, but `make verify-generated` exits 0 and prints
`verify-generated: OK (generated artifacts match their Go sources)`. This was
measured on a synthesized instance of that condition.

Mitigation actually measured: on the *same* tree, `make verify-doc-regions` exits
2 with a `stale_region` HIGH finding naming the file. So the doc-region class is
covered by the sibling guard, and `check-impl` runs `verify-doc-regions` **before**
`verify-generated` (verify the order by reading the `check-impl:` line).

Residual gap: a generated artifact that is **neither** a declared doc region
**nor** in `GENERATED_PATHS` is seen by neither guard. It ships stale and green.

What a caller or CI currently believes that is false: that a green
`verify-generated` means every generated artifact matches its generator, when it
means only that the enumerated paths do. The guard's advertised reach exceeds its
actual reach.

Discriminating "cannot evaluate" from "violation found": a guard must never
report one as the other. An operational failure (git cannot read the repo, `diff`
cannot open a directory, `jq` is not on PATH) is not a finding, and
reporting it as a finding sends the reader to a remedy that cannot work — the
drift message says "run the generator", which does not fix an unreadable repo.
Both guards in this section reserve exit 2 (with a message naming which command
could not evaluate) for argument misuse and for `git`/`diff`/`cmp` operational
errors; `arm 5`/`arm 6` and `A10` prove it. `verify-bundled-compare` also exits 2,
naming `jq`, when `jq` is not on PATH: it resolves `jq` before its first
inventory read, and `A12` proves it with a PATH that resolves every other tool the
guard needs. An inventory that `jq` cannot parse is **not** in that class:
`verify-bundled-compare` exits **1** for it, and `A6a`, `A11` and `A11b` assert
exit 1, because a malformed *committed* `inventory.json` is a defect in the
artifact under check, not in the environment. *(Corrected: this paragraph
previously listed `jq` parse failure as an exit-2 case proven by `A10`, which
neither the script nor its selftest does.)*

Method lesson: an arm that a mutant of an unrelated branch also satisfies does
not isolate the branch it was written for, so a selftest's arm count overstates
its coverage. Coverage is only demonstrated when each refusal branch is neutered
by a mutant that exactly its own arm catches. Two consequences follow. First,
where two branches share a message, neither arm can isolate either branch (the
entry-list validations here were split into distinct manifest/binary messages so
that each could be isolated). Second, an operational check whose branch is also
exercised by every arm that makes an earlier command fail is unproven until a
fixture exists where only that command fails — a commitless repo (diff fails,
ls-files succeeds) plus a PATH shim (ls-files fails, diff succeeds) are the two
such fixtures here, and they are why the two operational checks carry separate
arms.

A selftest's green is scoped to the harness that ran it: a recipe can pass locally
and fail in CI when the make running it differs. A backslash-newline inside a
quoted program in a recipe is collapsed into a space by GNU Make 3.81 but
preserved on GNU Make 4.x, so the same selftest compiles the program
locally and hands the program a malformed one in CI. Keep such programs on one
logical line, and treat a local green as evidence only about the local make.

## Remaining unproven

"All proven" was never the goal. What remains unproven, and precisely what that
leaves open:

- **`verify-vendor` — Tier C.** Its refusal branch is unreachable on this corpus:
  the recipe starts `if [ ! -d vendor ]` and returns OK, and there is no `vendor/`
  directory. So today the guard cannot refuse anything. A cheap hermetic selftest
  is not available: it would either run `go mod vendor` inside `make check`
  (unacceptable cost; needs the module cache or network) or drive a synthetic
  vendor fixture while skipping the regeneration step, which proves a weakened
  path rather than the guard. Filed, not done: its comparison half is structurally
  identical to `verify-generated`'s, so if weft ever adopts vendoring, the cheap
  move is to reuse `internal/scripts/verify-generated-drift` with a label argument
  and inherit the Tier A proof. That reuse is deliberately not done now, because
  the guard is inert and the code would be unexercised.
- **`lint-pending-purity` — Tier B.** Its Go tests are its implementation, so a
  regression in the *target's* wiring is unguarded. Named hazard: the target is
  `go test ./tools/lint-core-purity -run '^TestPending_'`, and `go test -run
  '<pattern matching nothing>'` exits 0 with "no tests to run", so a change that
  makes the pattern select zero tests passes silently.
- **`verify-doc-regions` — Tier B.** The library's discrimination is proven, and
  `verify-doc-regions-selftest` now watches the entrypoint map a refusal to a
  nonzero process exit through three fixtures (deterministic, nondeterministic,
  empty registry). Not covered by that: whether `make -j` serializes the
  pre-flight before it — an ordering property of the `Makefile`, read there.

## Governing record

This inventory is an instance of
[ADR 0017](../adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md):
a guard whose advertised reach exceeds its actual reach suppresses the fix for its
own gaps, because the green result is taken as coverage. Documenting the actual
reach is the mitigation; the finding above is the case in point.
