# Maintainer guide

The rules and traps that bite people (and agents) changing weft itself. The root
[`AGENTS.md`](../AGENTS.md) is the short index; this is the detail behind it. Users start at
[README.md](../README.md); contributors also read [CONTRIBUTING.md](../CONTRIBUTING.md).
Package-by-package structure: [architecture.md](architecture.md).

## Lifecycle YAML is the source of truth

Statuses are edited by hand exactly once, in the canonical SDLC workflow YAMLs under
`sdlc-contract/workflows/`. They are published by the `sdlc-contract` subdirectory module;
weft-local imports it through `sdlccontract.MustRead(name)` and runs `gen-lifecycle` against
the embedded files, and out-of-tree SDLC plugins do the same. Everything downstream is
generated: Go status constants (`tools/gen-lifecycle`), OpenAPI enums, and downstream
clients. `make generate && git diff --exit-code` is the drift check. The full
edit-regenerate-commit cycle is in
[architecture.md](architecture.md#lifecycle-yaml-source-of-truth-arc) and
[sdlc-contract/README.md](../sdlc-contract/README.md).

`make check` is the drift gate: `verify-doc-regions`, `verify-generated` and
`verify-bundled-package` are `check-impl` prerequisites, so generated-artifact,
generated-region and bundled-package drift fail the build instead of merging green. Still
yours to get right: after changing anything non-Go under `plugins/*/`, run
`make stage-bundled-package`, commit both artifacts, and prove the change reached a user
(`make build && weft <cmd> --help`). A green verify target and correct CLI output are
different claims. Host-embedded docs (`internal/mcp/docs/*.md`,
`plugins/weft-platform/skills/*.md`) are `//go:embed`-ed, not staged, so the proof there is
a rebuild plus `weft docs get`. Mechanism:
[bundled-plugins.md](architecture/bundled-plugins.md#bundled-staging-the-drift-you-can-merge).

## Critical rules

- **stdout in MCP mode is JSON-RPC only.** All logging goes to stderr.
- **Storage returns sentinel errors, never `nil, nil`.** The neutral sentinels live in
  `core/apperrors/errors.go`.
- **Update structs use pointer fields** (`*string`, `**time.Time`); nil means "don't change".
- **Optimistic concurrency on every update**: `UPDATE ... WHERE id = ? AND updated_at = ?`,
  returning `ErrConflict` on zero rows.
- **Schema versions live in code, never in prose.** Read the `SchemaVersion` const in
  `plugins/weft-local/internal/storage/sqlite/schema.go` and bump it on every DDL change.
  The two core-owned stores version independently (`internal/quest/schema.go` and the
  `internal/daemon/escalation` store). A version quoted in a doc was once six behind the code.
- **Handle pre-v0.10.0 escalation databases manually.** The operator will migrate
  any remaining copies by hand because automated migration is no longer planned.
- **Timestamps in lexically-ordered SQLite columns go through `core/timefmt.Format`, never
  `time.RFC3339Nano`**, which is variable-width, so `.1Z` sorts after `.12Z`. A `rowid`
  tiebreak does not fix it. Wire encodings may keep `RFC3339Nano`:
  [timestamp-encoding.md](architecture/timestamp-encoding.md).
- **OODA loop principle.** Every tool response, error and hint must support the caller's
  observe-orient-decide-act loop. A refusal should explain the failed precondition and
  name a recovery action. Required evidence that cannot be evaluated is not a pass;
  do not degrade into permission or false success. Prefer prevention at the effect
  boundary: [mistake-proofing with poka-yoke](architecture/mistake-proofing.md).
- **Gate names, evidence contracts and the script-output contract have one source:
  `plugins/weft-local/internal/gatecatalog/`.** It is generated into `plugin.yaml`, the doc
  regions, `weft gate run --help` and the `script_output_invalid` error. Never hand-copy it.
- **Gates.** A binding must resolve against the active plugins' static declarations or it
  is a hard error; `allow_unresolved: "<reason>"` tolerates absence per binding, it does not
  skip the check (ADR 0003, 0004). An absent `on_unavailable` means `escalate`, and
  `ResolveUnavailablePolicy` is the one place its tokens become actions (ADR 0011). The
  worker fails closed per binding (ADR 0010), the `review` owner ranks by declared gate types
  (ADR 0008), and dispatch resolves the active project workflow through the shared loader
  (ADR 0009). Model and open items: [gate-authoring-surfaces.md](architecture/gate-authoring-surfaces.md).
- **Don't skip design review with `force=true`.** A clean reimplementation that omits
  critical behaviour passes every other gate. The same agent should design and implement: the
  design is a context primer. In weft-local, `designs review` checks for references to
  matching human decisions in the task's project. Independent attestation supplies approval.
  On weft-local task `update` and `batch`, `force=true` can bypass the normal status-transition
  checks and skip reaching review. `designs review` and `designs attest` offer no force switch.
  Other providers define force separately on the actions that accept it.
  [Verification pipeline](architecture/verification-pipeline.md#the-kbconstraintgate).
- **Design scoring has one source per fact.** Dimension weights live only in
  `plugins/weft-local/internal/gates/design/dimensions.go`; workflow YAMLs carry no weights and a
  guard test fails if one reappears. A dimension counts only on a run where a gate declares it,
  so a keyword gate that finds nothing adds no credit. Details and the guards:
  [verification-pipeline.md](architecture/verification-pipeline.md).
- **The daemon is a neutral driver.** `internal/cli/daemon_{worker,scheduler,runtime}.go`
  import no `plugins/weft-local` types and reach scheduling, gating and lifecycle through the
  `daemon` stdio protocol. All task lifecycle routes through the gate-enforcing
  `service.TaskService`, never raw `storage.update_lifecycle`. Preconditions fail closed:
  [daemon-stdio-protocol.md](architecture/daemon-stdio-protocol.md).
- **Core owns no domain.** `make lint-core-purity` enforces it structurally; the scanned
  packages, forbidden lists and per-package allowlists live in
  [`tools/lint-core-purity/`](../tools/lint-core-purity/main.go). Inline exemptions use
  `// purity-allow:<reason>` so reviewers see each one. Rationale:
  [CONTRIBUTING.md](../CONTRIBUTING.md#core-domain-neutrality).
- **Delete migrated host code; the plugin is the canonical home.** When deciding whether host
  SDLC code can go, default to yes: check whether the plugin already has the equivalent and
  whether one wiring import is all that keeps the host copy alive. Preserving such code "because
  it is still production-active" has been the wrong call before:
  [v9-entity-vertical-pattern.md](architecture/v9-entity-vertical-pattern.md).

## Hand-migrating legacy escalation tables

If Weft reports that `.weft/daemon.db` predates v0.10.0, **stop all
writers and readers**, including workers, daemons, MCP sessions and older
clients. Confirm that every process has released the store. Keep old binaries
offline permanently. They can recreate a second history.

1. Preserve the original database and its matching `-wal`, `-shm` and
   `-journal` files, if present, together in a private offline backup. Never
   delete a WAL to get past an open failure. From a working copy of that set,
   use SQLite's `.backup` to produce a standalone migration copy. Work on
   that copy only. The database also holds unrelated run and lease records.
2. Inspect `SELECT type,name,tbl_name,sql FROM sqlite_master ORDER BY name`,
   `PRAGMA integrity_check` and `PRAGMA foreign_key_check`. Compare the
   physical tables with [the historical schema](../internal/daemon/escalation/testdata/schema_v0.sql)
   and [current inbox](../internal/daemon/escalation/store.go). Record IDs,
   pending and resolved counts, timestamps, payloads, metadata and unrelated
   table counts. Old names that are views contain no history and need no
   action. Stop for maintainer reconciliation on corruption, mixed current
   and historical tables, unexpected dependencies, incompatible columns,
   unknown versions or any maintenance in progress. If only metadata survives,
   first recover the missing history or independently confirm it was empty.
3. In SQLite run `BEGIN IMMEDIATE`. For a previously stamped owner layout,
   first verify the ordinary owner state and compare the three triggers
   `escalation_maintenance_INSERT`, `escalation_maintenance_UPDATE` and
   `escalation_maintenance_DELETE` against the
   [owner definitions](../internal/daemon/escalation/owner_migration.go)
   with the historical table name. Drop only verified matching triggers on
   the source within this transaction. Current initialization recreates them.
   Preserve control rows, receipts and metadata. Execute only the applicable
   statements below, each with a physical source and an absent destination.

   ```sql
   ALTER TABLE escalations RENAME TO decision_inbox;
   ALTER TABLE _escalation_meta RENAME TO _decision_inbox_meta;
   ```

   Drop `idx_escalations_task` and `idx_escalations_pending` only if they
   match the historical definitions on the renamed history. Check the catalog
   and rows again. Use `ROLLBACK` on any discrepancy, otherwise `COMMIT`.
4. In an isolated copy of the project, open that copy with the current
   `weft worker escalations` command. Ordinary initialization completes
   current indexes, columns, triggers and timestamp normalization. Verify
   both inbox tables, owner fences, pending and resolved records including
   equivalent timestamp instants, other table counts, integrity and foreign
   keys. Close and reopen to check repeatability.
5. After closing all clients, make a fresh standalone SQLite backup of the
   verified result. With services still stopped, move the original set aside
   together and install the verified database with its original ownership and
   permissions and no stale sidecars. Restart current clients only. If checks
   fail, stop again, set the failed files aside and restore the whole original
   set together. Leave it offline until reconciled.

## Proportionate verification

Size the proof to the decision it supports. These rules come from the 2026-11-28
proportionality audits, which found most gate-host hours spent re-running full gates on
branches and re-measuring failures that were already understood (KB 202d85fe).

- **Three gate scopes, each with one use.** A hand-back or a merge runs the scoped checks:
  the tests and targets the change can reach, plus the guards over the files it touches.
  `make check` is the cheaper whole-tree gate, for a change whose reach is too wide to
  scope. It runs the product tests and the guards and lints outside `CHECK_FULL_ONLY_GATES`.
  It leaves out suites registered in `tools/check-selection/suites.json` unless their own
  files changed since the merge-base with `origin/main`. If selection cannot be resolved,
  it runs every path-selected suite. `make check-selection-inventory` shows what it would
  leave out. `make check-full` runs
  every suite and runs once, on the exact deploy commit. Re-running a full gate over code
  that already passed it adds hours and no information. A failure that only the deploy
  gate finds is fixed forward on `main` before deploying. Scoped checks do miss things a
  whole-tree run catches: one release's targeted packages all passed while a new MCP
  parameter broke the design field drift test in `internal/contracts` and a migration
  change broke the `sqlite/migrations` upgrade test, and CLI JSON and boot changes once
  broke plain `test/e2e` packages that no capstone exercised. The deploy gate is where
  that cost is paid, once (KB 71c982a1).
- **Verify shared-contract consumers at hand-back.** When a task changes a shared
  contract such as a gate's semantics, a schema, a wire type, or a served doc, run
  checks for the consumers found by the
  [Fence derivation](../plugins/weft-sdlc/skills/agent-dispatch-burndown.md#fence-derivation)
  consumer search. Run at least `make verify-generated` and the e2e packages those
  consumers live in.
- **A rerun names the decision it changes.** Before re-running a failed check, say what
  the second result would decide. One exclusive rerun is justified when contention,
  timing or memory pressure makes the first result ambiguous, or when an external event
  invalidated the run. A failure whose signature is already known (a listed intermittent,
  or a cause already diagnosed) is cited, not re-measured: a second loaded reproduction of
  a captured hang buys nothing.
- **Measure a rate only when a decision depends on it.** Three passes cannot tell a flake
  from a 20% failure rate, so when the next decision turns on the rate (whether a fix
  worked, whether a test may stay in the gate), measure one. When the test only guards
  gate speed, or the cause is already known, one run that shows the signature is enough.
  One before-and-after pair decides a timing acceptance criterion; a statistical campaign
  needs the operator's say-so.
- **Strict gate-host power evidence is for timing claims.** AC power, recorded power
  events, logged-in users and matched-host comparisons make a timing comparison credible.
  A functional gate needs none of them: use the host's power and sleep record only to
  interpret an interrupted run or a timing failure.
- **The cloud review is the design and code verdict.** When the active provider runs the
  cloud review, an approved `weft designs review` approves a design and an approved
  release-scoped `weft code review` approves code. Any acceptance criterion that asks for an
  independent or adversarial review is met by that approval. Spawn an extra reviewer only
  when the operator asks for one on a specific change, or when the cloud review is
  unavailable. On weft-local, `designs review` never approves, so an independent reviewer
  still records the verdict with `designs attest` (KB cb514df0, KB ccbbf20f).

## Verification traps

- **A change that touches prose runs the prose lints before it is pushed.** The scoped
  checks for a code change do not include them, so a doc section added alongside code
  first fails in CI. Run `make lint-oss-product-refs lint-docs-vocab lint-comment-id-leak
  lint-mirror-doc-links verify-doc-regions` for any change to a `.md` file, a help string
  or a comment. One PR passed its whole scoped gate and failed CI on a section heading
  that named a specific provider.
- **No lint reads a commit message.** Every commit pushed to a public branch stays
  reachable from its pull request after a squash merge, and a name or identifier in
  its body can only be removed by rewriting the branch, which needs operator approval.
  Check each commit body against the same rules as the files before the first push.
  Task text is an input too: sanitise names and identifiers out of a prompt before an
  engine sees it, because it will repeat them in commit bodies and prose.
- **Doc-region generation builds local Go packages before running generators.**
  The Make targets enable `--build-go-generators` in weft-local's internal
  docregions CLI for simple `go run ./package [args...]` registry commands.
  Each distinct package builds once per operation with a separate build deadline.
  Build failures report `generator_build_failed`. Each prepared executable gets
  the full registry timeout on every run and produces fresh output, with two
  independent runs under `--paranoid`. Each run's output is validated against its
  own target. Other command forms retain their original execution path and timeout.
  Temporary executables are removed afterwards, and isolated `verify-generated`
  copies compile from their own source. The stable environment retains
  `GOMAXPROCS` while excluding semantic `GOFLAGS`. Opt in only for generators
  that can run from a temporary executable and use source that stays fixed
  throughout the operation.
- **Never `--no-verify` a commit.** The commit hook uses the pinned `golangci-lint`
  (ADR 0007). Install the hooks with `make hooks`. The deploy gate also uses that pin
  for its cross-platform `ineffassign` check and selftest.
- **Generated-artifact verification preserves working edits.** `verify-generated` runs
  generation in a private snapshot, then compares fresh output with working content and
  `HEAD`. It derives doc targets from `.weft/doc-generators.yaml` and whole-file output
  pathspecs from per-producer `GENERATED_OUTPUTS.*` registrations in the Makefile.
  New regions need no second list; new whole-file producers must register their outputs.
  Unregistered outputs remain outside this guard. Explicit `make generate` writes in place.
- **A green run certifies the tree it ran on.** A squash merge makes a new commit; if you need
  a verdict for what landed, run it on the merged commit. The host binary stamps its revision,
  so a tree-identical commit is not an input-identical one.
- **Gate from a clean checkout of the exact commit.** Run a whole-tree gate in a detached
  worktree that holds only the commit. The worker runtime-path single-owner guard
  scans tracked and non-ignored untracked Go files. Other guards walk the filesystem
  directly, so scratch trees, evidence directories and copies of the repository can
  widen their scans. A fresh worktree holds only the placeholder bundled binary, so
  run `make build` before either gate to supply the bundled binary the tests need.
- **Known intermittent e2e tests** have one list, with the symptom each shows:
  [e2e-harness.md § Known intermittent tests](architecture/e2e-harness.md#known-intermittent-tests).
  If one fires on an unrelated diff, cite its listed symptom and show your diff does not
  touch it; rerun or measure only as [§ Proportionate verification](#proportionate-verification)
  allows. Never raise a deadline to hide one.
- **Engine tests are hermetic: no installed agent CLI, no first-exec cost in a budget.**
  A test that needs an engine binary supplies its own fake; a fixture that only
  *declares* an executor puts a non-invokable stub first on `PATH`, because app
  init resolves declared executors and fails closed. A fake run under a small
  deadline is written with `internal/executor/executortest.WriteFakeEngine`, which
  executes it once before the timed run: macOS charges a fresh executable's first
  exec a one-time check that grew to seconds when many started at once, and that
  cost once ate 300–500 ms budgets before the fake ran. When a test asserts output
  written *before* a timeout, fire the timeout from a readiness signal the fake
  writes (`execproc.Spec.TimeoutSource`,
  [execproc-cli-primitive.md](architecture/execproc-cli-primitive.md)), not a
  wall clock. A host with no agent CLIs installed is therefore a valid gate host,
  and the useful instrument for finding a new ambient dependency.
- **The fleet SSH tests need a real same-UID `sshd`, and they fail rather than skip
  without it.** `internal/daemon/fleetssh` launches a loopback `sshd` to prove the
  transport and the absence of any weft listener; a silent skip would let a gate
  host certify none of that. A host that cannot run one (root, no OpenSSH server,
  no loopback bind) sets `WEFT_FLEET_SSHD_SKIP=<reason>`, and each skipped test
  prints that reason beside the observed failure.
- **A test never writes into the checked-out tree.** A probe test that wrote a `.go`
  file into `internal/cli` raced a parallel test that walks the real repository (it
  listed the probe, then failed to open it) and failed `make check`. Copy what a
  probe needs into `t.TempDir()` and probe the copy; keep guards over the real tree
  read-only.
- **HOME isolation leaves the OS keychain shared.** Worker-capable test packages
  get `WEFT_WORKER_KEYCHAIN=off` and a random package scope from
  `runtimeenv.Run` or the e2e runner's worker setup. Use
  `runtimeenv.WorkerEnv` when constructing a child environment. Build real test
  hosts through `e2ehost` or `cliartifact`, which require the
  `weft_test_host` tag and verify that the binary excludes the native keyring
  dependency before it runs. The source guard checks that test builds use these
  owners. [E2E build and environment contract](architecture/e2e-harness.md#the-binary-a-test-runs)
- **A test never writes into the operator's real `~/.weft` either.** Gate runs require a
  fresh per-run HOME. Use `tools/check-runtime-isolation/run-isolated` to create it
  and clear the runtime override. The checker compares metadata across the per-run
  `HOME/.weft`, skips exactly `runtime/workers` before stat, and retains the
  identity-verified foreign-run target exclusions, reporting each excluded run.
  KB bb3495e4 (operator amendment to e7248a35, 2026-10-25) additionally permits
  complete validated foreign-content weft-local cache entries **only when the
  entire observed run has no own-entry write and no unattributable cache write**.
  Either disqualifier retains every cache delta as a finding; every admitted
  exclusion prints its full content/binary checksums and correlation proof.
  There is no cache allowlist. The exact path `$HOME/.weft/auth.json` alone is
  exempt, for created, modified and deleted, because an installed storage provider
  rewrites it on every token refresh (KB de517153); the `.weft` directory change
  that file alone explains is exempt with it, and any other changed child keeps
  that finding. Other observed writes leave findings. Preserve the evidence and rerun with a
  fresh isolated HOME. A validated marker's aggregate digest and executable checksum prove
  content identity, **not which process wrote it**. The existing offline Go probe
  reuses the materializer's digest; a missing real staged binary or a changed
  reference disables all cache exclusions. A future regression pruning without
  materializing the own entry (including regressed isolation in
  `tools/prune-bundled-cache` tests), or a leaked non-tree test-fixture bundle,
  can still be classified foreign when the guard is clear. The manual pruning
  tool itself is operator maintenance, described below; it has no special
  handling in the checker. Auth contents are never read. This is a before/after
  metadata comparison with bounded cache content evidence, not an event trace;
  transient or fully restored changes and writes inside excluded allocations can
  escape it. The full exclusion rules and limits are in the
  [checker README](../tools/check-runtime-isolation/README.md). See also
  [CONTRIBUTING.md § Continuous integration](../CONTRIBUTING.md#continuous-integration).
  Run your own pre-merge checks the way the gate runs them, without a friendlier
  environment.
  The first run in a fresh isolated `HOME` pays bundled-plugin materialization.
  `make print-test-timeouts` reports `default` for `GO_TEST_TIMEOUT` (10m),
  `serial` for `SERIAL_TEST_TIMEOUT` (15m), and `canary` for
  `CANARY_GO_TEST_TIMEOUT` (60s). Native test output reports package elapsed time.
  Use an isolated `go test -json` invocation for timing diagnostics.
- **`weft_home_isolation_cannot_evaluate` is no verdict.** A gate aimed at the
  invoking account’s own home refuses before launch with `real_home_unsupported`.
  An unresolved identity refuses with `home_identity_unverifiable`. The checker needs a
  native process census and its own helper build. Inside a sandbox that forbids
  process enumeration, or when the helper build misses its deadline under load, it exits
  2 without running anything conclusive. Re-run it where the census is allowed, at a
  normal load. If an agent sandbox refuses the census, run the wrapped command outside
  the agent; never let the agent escalate out of its sandbox to get a result. The
  signal names its cause; see the [checker README](../tools/check-runtime-isolation/README.md).
- **Source-scanning guard tests find code by function name.** Several guards parse or
  rewrite named functions; for example `internal/storepaths/read_policy_ownership_test.go`,
  `internal/daemon/scheduler_producer_composition_test.go` and
  `internal/cli/enrolltest/adhoc_enroll_recorder_test.go`. Moving a guarded body behind a thin
  wrapper, or merging it into another function, makes the guard fail or stop seeing the
  code it protects. Keep the guarded name owning its body, and when a guard goes red
  after a refactor, fix the structure rather than the guard.
- **A weft-local `SchemaVersion` bump reaches packages you did not touch.** Before you
  call a bump done, run `go test ./plugins/weft-local/...`, not only the packages in the
  diff: a gate once caught a fixture in an untouched package that broke because it was
  coupled to the current schema. Also add an upgrade test that opens a real database
  at the previous version through the production opener (`storeinit.OpenSQLite`) and
  writes a row to the changed table; `release_review_upgrade_test.go` in
  `internal/storeinit` is the pattern. A migration test that builds its own store
  proves the DDL, not the upgrade a user runs.
- **Test fixtures copy tables by named columns, never `SELECT *`.** A fixture that
  builds an older-version store by copying from a current one with `SELECT *` breaks,
  or silently carries new columns, the moment the schema adds one. Name each
  historical column and fail loudly when one has no source.
- **A check nobody has watched fail is not proven:**
  [mutation-proof-method.md](architecture/mutation-proof-method.md).
- **Pinned Go raw builds in nested linked worktrees can stamp the enclosing checkout.**
  Development `make build` omits automatic VCS metadata for linked (file-marker)
  checkouts, so their native stamp is absent, never wrong; ordinary clones retain it.
  Older controls can still report the parent revision. Attribute by the linker stamps or
  `weft --version`: [host-binary-staleness.md](architecture/host-binary-staleness.md).
- **Editing a staged bundled file does not reach a user until you restage.** The materialized
  bundle cache is keyed by a digest of `inventory.json`, so an edited staged file with an
  unchanged inventory can be served from the existing cache and a test "passes" without
  exercising your change. Change the source, run `make stage-bundled-package`, and commit both.
- **An isolated `HOME` is not an isolated weft project.** weft finds its project store by
  walking up from the working directory to the nearest qualifying project. A
  checkout’s own configuration can select a different plugin. Run probes from an
  isolated project root and verify the serving plugin. Database selectors apply
  within an established project.
- **A test that uses a unix-only helper needs the same build constraint as the helper.**
  `make verify-windows-test-vet` vets Windows production and test source in every
  workspace module and builds and links each module's production packages for every
  Windows release architecture with CGO disabled. A test file without
  `//go:build unix` (or `darwin || linux` when it drives real process groups)
  that calls a helper defined only for unix fails there with `undefined`, even though
  every darwin and linux run passed. Split the platform-neutral tests into their own
  file rather than constraining them away, and sweep every test file the branch adds
  or changes, not only the one the gate named.
- **The pinned Go refuses `-overlay` entries for files under the module cache.** An
  auto-downloaded toolchain's `GOROOT` lives inside the module cache, so overlaying a
  standard-library source to inject a fault fails to build there even if it builds
  against a locally installed Go. Inject the fault one layer up, through the
  repository's own wrapper or an injected dependency, and assert every fault is hit.
- **Fixture directories are not owner-only by default.** `t.TempDir()` creates its
  directory with mode 0755, but managed worktree directories must be a real owner-only
  (0700) directory (`privateWorktreeDirectory` in `core/executor`). A pool or root
  handed to a managed provisioner straight from `t.TempDir()` fails provisioning with
  `must be a real owner-only directory`, before anything the test meant to exercise runs.
  Create such directories with `os.Mkdir(path, 0700)` (or chmod them) and assert the mode.
  On macOS the temporary directory sits under `/var`, which resolves to `/private/var`,
  so compare temp paths after `filepath.EvalSymlinks`, never with `filepath.Rel`
  against an unresolved base.
- **A test-only process helper must not find itself.** A waiter or cleanup step that
  locates processes by matching command-line text (`pgrep -f`, `ps | grep`) matches its
  own command line and its siblings', and can wait forever or signal the wrong process.
  Identify processes by the PID the test started, and check identity (PID and start
  time) before signalling.

## The `core` and `sdlc-contract` modules

`core/` and `sdlc-contract/` are separate Go modules in the root `go.work`. The root
module and `plugins/weft-local` import `core` freely; `core` never imports back.

- **Out-of-tree plugins vendor `core` and `sdlc-contract` separately.** A change here
  does not reach them until their pin is bumped and re-vendored; that drift once
  shipped a doc telling agents to run a removed command.
- **Released consumers pin published module versions.** For a pre-release
  integration that needs a particular commit, resolve the pseudo-version with
  `go list -m wefthq.dev/weft/core@<merge-sha>`. Describe downstream effects of
  an exported contract change in the PR.
- **Develop paired changes in `go.work`.** When the host needs new nested code,
  publish the affected submodule tags from the release candidate, bump the
  root pins and sums in standalone mode, align the version-specific replacements
  in `go.work`, and pass `make check` before merging
  an incompatible host change. The first cut uses the [publication runbook](publication-cutover.md).
- **After publication, a PR that changes a nested module ships its own version.**
  `make refresh-publication-sums` refuses to rewrite a published version, so the PR
  pins the next unpublished one. The author changes the module; the merger assigns
  the version. Whoever authors the change, a person or an engine, leaves the root
  module pins, `go.sum` and `tools/wirecompat/breaks.json` alone and says in the
  hand-back that a version bump is needed. The number is decidable only at merge:
  PRs merge one at a time, and engines that picked "the next version" at run time
  chose versions that another PR took first or that were already published. Every
  PR that changes `sdlc-contract/` needs its own version, including one that edits
  only its embedded `docs/*.md`. When two such PRs are split for review, each takes
  its own version, in merge order. Order of work:
  - Review first, then tag the reviewed head. Before pushing the tag, check that the
    tag is absent, that it is the next version after the latest published one, that the
    PR branch on the remote still points at that head, and that the module's diff from
    the previous tag is exactly the reviewed files. After pushing, check that the
    public module hash matches the PR's `go.sum` line.
  - A CI run that fetches modules before the tag exists fails with `unknown revision`.
    Rerun it after tagging, and merge only on a green run that started after the tag
    was pushed. A run that starts after the tag passes on its first attempt.
  - Versions are cumulative. A PR that bumps a module merges `main` first, so that
    its tree contains the previous version. When two PRs both want the next number,
    the first one reviewed and gated takes it, and the other re-bumps after merging
    `main`.
  - A tag never moves. A change under the module after tagging, even a pure file move
    for the file-length cap, needs the next version. A change elsewhere in the PR
    leaves the tag valid. Prove that with an empty
    `git diff <tag> <new head> -- <module>/` and record the result in the PR body.
- **A worktree outside the repo is not in `go.work`**, so gopls reports phantom
  `could not import wefthq.dev/weft/core/...` and `use of internal package` errors.
  `go build` and `make check` are ground truth; do not restructure code or edit
  `go.work` to satisfy the editor.

## Workspace-scoped reads

With the bundled plugin, releases, tasks, epics, journeys, designs and decisions
lists, plus decisions and knowledge searches, require a project scope. Choose a
project explicitly with `--project-id <project-id>`, or configure a workspace:

```bash
weft workspace create <workspace-name>
weft workspace assign <workspace-name> <project-id>
weft workspace bind <workspace-name>
weft tasks list --json
```

The plugin unions all projects assigned to the workspace. An explicit project
wins over the workspace. An unbound directory, unknown workspace or workspace with
zero projects refuses with `WORKSPACE_SCOPE_REQUIRED`. Use `--all-projects` only
for an intentional cross-project inventory; do not combine it with `--project-id`.
Release, task, epic, status, query and label filters intersect the chosen scope;
a release ID or label alone does not establish scope. Release lists still exclude
archived rows unless `--all-statuses` is supplied. Every successful list/search
response echoes `applied_filters.scope` and `applied_filters.source` (`explicit`,
`workspace` or `all`), with workspace identity for workspace-derived scope.
MCP uses the plugin parameters `project_id` and `all_projects` for these choices.

MCP calls carry no caller cwd. One daemon serves the workspace of its
`WEFT_PROJECT_ROOT`; a rebind takes effect on the next CLI invocation or daemon
restart. Recovery reuses the name attached at startup. Linked and detached-HEAD
worktrees agree through the common Git directory. The bundled plugin's local store
remains per checkout: pass the SAME `--db <store-path>` to read the main checkout's
assignments from a worktree. With a DIFFERENT store and no assignments, a read is
REFUSED (`WORKSPACE_SCOPE_REQUIRED`), never silently empty. Membership is not copied
between stores.

Project-less rows are excluded by workspace and explicit-project reads. Intentional
inventory with `--all-projects` can see them, subject to the ordinary query and
archive filters. Journeys inherit ownership through their epic and designs through
their task; a missing parent has no project ownership. Do not infer that a row was
deleted from its absence in a scoped list. Use the report below to inventory those
rows; normal reads do not backfill or archive data.

## Reporting project-less rows after deploy

After deploying workspace-scoped reads, inventory existing local data before
assuming a newly empty scoped list means rows were deleted. Verify that the active
storage provider is the bundled `weft-local` plugin and select its local database
with `--db <store-path>`. Start with:

```bash
weft projects report_unassigned --db <store-path> --dry-run --limit 200 --offset 0
```

The plugin declares this action and emits JSON; it requires no workspace binding
or project scope. It is always read-only, including without `--dry-run`. The flag records
operator intent in `dry_run`; it does not enable a different disposition. The
report covers releases, tasks, epics, journeys, designs and decisions, including
archived rows. Journeys derive ownership from their epic and designs from their
task; missing parents and parents without a project are unassigned too.

Read `found` and `counts` as totals across the whole snapshot, `reported` as the
number of rows on this page, and `acted_on` as zero: nothing was changed. Each
`items` entry names an `entity_type`, `id`, `reason` and null
`effective_project_id`. Reasons distinguish `missing_project_id`, `missing_epic`,
`missing_task` and `parent_missing_project_id`. An empty store emits all six zero
counts and an empty items array. `applied_filters.include_archived` is true.

Pages are ordered by entity type then ID. Increase `--offset` by
`pagination.count` until `pagination.has_more` is false. The default limit is 200;
limits from 1 to 1000 and nonnegative offsets are accepted. Counts and each page
share a read transaction; pause concurrent data changes when collecting multiple
pages for a stable audit. Retain the JSON report and decide ownership manually
through normal entity commands. No backfill or archive is inferred from labels.
To inspect rows through ordinary lists, use `--all-projects` and, for archived
releases, `--all-statuses`; the report does not alter normal list filters.

**Note:** this report reads only weft-local's store. Another installed storage
provider's rows are outside its reach.

## Sandboxed Codex lane brief

For managed ad hoc Codex or a manual workspace-write lane, use a fresh
session token before launch. An in-sandbox refresh cannot save credentials.
Warm the host's plugin cache and check a known task with `weft tasks get`.
Keep claims and status changes with the executing lane or runner outside
the engine by convention. The engine may read tasks and write declared outputs.

1. Use the default `~/.weft/runtime` or select an absolute, physical, owned
   0700 `WEFT_RUNTIME_DIR` outside the project, Git metadata and Codex login
   directories before starting the host. Keep the same runtime for the entire
   lane. For the manual commands below, set `WEFT_RUNTIME_DIR` to the physical
   runtime path even when using the default.
2. The managed launcher prepares the journal automatically. For manual
   launches, before configuring Codex create the direct child with
   `mkdir -m 0700 "$WEFT_RUNTIME_DIR/maintenance"` if absent. Verify both
   new and existing directories are real, owned by the lane user, mode 0700
   and canonical. Refuse symlinks, redirected credentials and overlaps.
   Only that child gains journal write access. Never grant the runtime,
   workers, `~/.weft` itself, `~/.weft/auth.json`, `~/.codex` or `CODEX_HOME`.
   Keep all grants separate from credentials and issuer material.
3. For manual `codex exec` and every `codex exec resume`, allocate a new
   private 0700 scratch directory and set both `TMPDIR` and `GOTMPDIR` to it.
   Pass `-c 'approval_policy="never"'`, `-c 'sandbox_mode="workspace-write"'`,
   `-c sandbox_workspace_write.exclude_slash_tmp=true` and
   `-c sandbox_workspace_write.exclude_tmpdir_env_var=true`. These prevent
   implicit grants from exposing a runtime under a temporary directory.
   In **one** `-c sandbox_workspace_write.writable_roots=...` JSON array
   retain only the verified Git and build paths, the exact scratch leaf
   replacing implicit temporary access and the absolute maintenance child.
   Use a JSON encoder for paths. Pass `-c shell_environment_policy.set.NAME=...`
   for each of `WEFT_RUNTIME_DIR`, `TMPDIR` and `GOTMPDIR` with its JSON-quoted
   value. Retire scratch only after confirmed drain.
4. Before relying on a CLI version, check fresh and resumed shell commands
   in an isolated fixture with a runtime under a normally writable temporary
   root. Verify the selected runtime, task read, journal replacement and
   scratch write. Require denied writes to an existing workers sibling and
   fake login file. Include the supported minimum 0.172.0 and 0.179.0 in
   macOS verification. The version probe alone cannot prove Seatbelt behavior.
   If confinement cannot be verified, keep enrolled commands outside the
   sandbox until verified.

See [stage settings](architecture/stage-execution-settings.md#journal-access-in-a-workspace-write-lane).

## Working with weft's own task tools

weft is developed with weft. These traps are in the product today:

- **In weft-local, `tasks log_progress` records progress and never changes status.**
  Status follows the workflow state the worker acknowledges through the workflow-state
  contract. A plugin that has not adopted that contract may still move status on progress.
  When you are not using weft-local, re-read the task after `log_progress`.
- **Its `workflow_guidance` lists `tasks action=complete` as a required action**, and the
  shipped `coordinator-task-discipline` skill says to treat guidance as a contract. For a
  dispatched executor that instruction is addressed to the coordinator: report readiness, do
  not complete.
- **`progress_log_count` is declared as a count and never incremented.**
- **`tasks get` has no `summary` field, and that is not data loss.** Completion summaries and
  progress notes persist in the status history; read them with
  `weft tasks list_status_history --task-id <id>`.
- **An admitted weft-local claim reports `authorship.outcome` and `authorship.reason` for
  every evaluated outcome.** With no approved design, the outcome is NOT_APPLICABLE; read
  the returned classification rather than inferring it from task status.
- **`tasks update --update-fields '{"description":…}'` works** for long text fields.
- **Pass long text via a file**: `--summary "$(cat file)"`. Backticks inside an inline
  double-quoted argument are command-substituted by the shell, which has run `make check` by
  accident.
- **Ordinary design approval runs `weft designs review --task-id <task-id>` and then
  independent `weft designs attest`.** If review is unavailable, the local operator
  can use the [audited override](architecture/local-design-attestation.md#audited-operator-override)
  with an explicit approver and reason after any dispatch ownership has cleared.
- **`design.enforcement_enabled` is not a config key** (`config.Keys()` is a fixed set);
  process definitions are the real control.

## Deploying a release

Before switching lanes or users to a new host release, run `weft plugin check <name>` with the new binary for each installed out-of-tree provider and confirm its core version matches the host’s or the change is explicitly declared compatible with that provider’s version.

Run `weft releases update --release-id <id> --status deployed` **from the repo checkout via
the CLI**, never over MCP: the `release_shipped` gate reads the calling process's cwd. Never
`force=true`. `cancelled` tasks are excluded from the completeness basis by design, so never
delete one to clear a deploy. Run the full release review with `--base-ref` set to
the commit before the release’s first PR. Without `weft-review.yaml`, a complete
static pass satisfies weft-local’s code-review check. No release attestation opens.
To require independent review, commit the policy with `attest` or a command
reviewer in `required`. Use `weft code attest` for a pending required attestation.
The latest attempt for each reviewer counts. HIGH or CRITICAL from any recorded
reviewer blocks deployment, including optional reviewers. Only eligible HIGH
findings allow audited deferral. For `release_review_required`, replace historical
V1 evidence by [rerunning the release review](architecture/code-review-invocation.md).
A refused transition leaves the release unchanged. Read the reported violations. The gate does not run CI, which once let a red CI
go unnoticed for about nine days because development worktrees carried a staged binary that
CI lacked. Contract: [release-deploy-ceremony.md](../sdlc-contract/docs/release-deploy-ceremony.md).

**The build verdict for a deploy is `make check-full` on the exact deploy commit**
([CONTRIBUTING.md § Continuous integration](../CONTRIBUTING.md#continuous-integration)):
run it in a clean worktree at that SHA, read the exit status from its own file, and record
the SHA, start and end times, package and failure counts, and what was skipped in the release
note. A queued or refused Actions run is not a verdict.

For the opt-in two-host equivalent, record `make check-full equivalent (split)`,
the direct combined exit status, and the manifest, run request, terminal
shard results and final guard evidence. Keep the host identity, admission,
platform and toolchain, start and end times, wall time for each shard and the
combined run, package and target counts, failures, inherited skips and log
references. Use the same exact deploy commit and keep the ordinary release
review evidence. The single-host procedure remains the fallback for missing
or refused evidence. See the [two-host procedure](architecture/check-shards.md).

Agentic reviewers can surface new findings in later rounds. Fix blockers or
seek an operator decision on eligible deferrals. A fix changes the deploy commit.
Run `make check-full` and the complete release review again on that commit.
A diagnostic batch on unchanged files cannot certify a new release head.

**Hold merges to `main` from choosing the deploy commit until the transition
succeeds.** The weft-local `release_shipped` gate refuses a deploy checkout that is
behind or diverged from its upstream. A merge that lands mid-ceremony therefore
forces a new deploy commit and re-runs the checks bound to it. The review needs a
named branch that tracks `origin/main` at the deploy commit; a detached HEAD is refused
unless `--base-ref` is supplied. CI on `main` runs with `cancel-in-progress`, so each
merge cancels the run on the previous one. When merges land faster than CI finishes,
no commit gets a verdict. Treat the run on the last merge of a batch as the batch's
verdict, and pause merging when a verdict is needed (bisect if it is red).

**Write the squash subject and body from the PR's own title and body.** Read them at
merge time; never compose them from memory of the task. A misdescribed squash message
on a public `main` can only be corrected by rewriting history, which needs operator
approval.

A verdict on a PR head is evidence for the squash-merge commit only because the two
have the **same tree**: compare `git rev-parse <commit>^{tree}` for both and record both
hashes in the release note, rather than asserting "checked on the merged commit". After a
rebase, compare the PR's diff against its old and new bases; if the patch is byte-identical,
the earlier review verdicts still describe it. For weft-local, rerun the release
review at the actual deploy commit even when the trees match.

**When `main` has moved since the PR's checks ran, predict the merged tree instead of
merging `main` in again.** `git merge-tree --write-tree origin/main <PR head>` prints
the tree a squash will produce and reports conflicts without touching any ref. If it
is clean, squash with `gh pr merge --squash --match-head-commit <PR head>`, then
confirm `main`'s tree equals the predicted one. Merging `main` into the branch
instead moves its head, which voids the checks and the review bound to it. This is
sound only when the commits that landed in between do not touch what the PR's checks
exercised; say which files they changed when you record the two hashes.

**Send a merge hold before the PR's checks finish, not when they turn green.** A
message reaches a busy agent only when its turn ends, so a hold sent at "green" can
arrive after the merge. If you need a completed `main` run, name the run and the
commit in the hold, and lift it explicitly.

## Worktrees and parallel agents

- **All worktrees share one git common dir, including the stash stack.** Never bare
  `git stash`/`git stash pop`; use a WIP commit, or `git stash push -u -m "<tag>"` and
  `git stash apply <sha>`. Restore a mutation from saved bytes, never `git checkout`.
- **Concurrent git access from sibling worktrees can expire test deadlines.** CPU load alone
  did not reproduce it; a sibling's `make check` did. A run disturbed that way is void.
- **A session's working directory can be moved into a sibling's worktree mid-task.** Use
  absolute paths in every command.
- **`go build ./...` from the root covers only the root module** (`go.work` also uses `./core`
  and `./sdlc-contract`); `make check` covers all three via `check-modules`.
- **`make check` and `make check-full` share a per-user machine-wide lock.**
  Waiting is not first-come-first-served. With several branches in flight, integrate the ready
  branches on current `main`, run the scoped checks once on that combined tree, merge them, and
  confirm `main`'s tree equals the tree you verified. Every merge moves `main`, so a green on a
  branch cut before the latest merge certifies a tree that will not land.
- **A script that waits for "no gate running" must match real processes, not command-line
  text.** `pgrep -f 'make check'` also matches other agents' prompts, watcher loops and
  quoted scripts, and a waiter can deadlock against another waiter whose own command line
  matches. Match the executable and its exact arguments (a `make` process whose first
  argument is `check` or `check-full`), or probe the lock the gate holds.
- **A push to a branch voids a gate already running on it.** Freeze a branch once its gate
  starts; if its head moves, rebuild and re-run rather than merging the old verdict. A
  freeze sent together with the gate start can arrive after the branch's agent has already
  started work you asked for earlier. That happened three times in one release, voiding a
  25-minute gate each time. Before starting the gate, get the branch's agent to confirm
  "no pending changes; head is <sha>".
- **Stacked branches conflict after the first squash merge.** When branch B contains branch
  A's commits and edits the same files further, squash-merging A makes B conflict with
  `main`. If `main`'s tree after the squash equals A's gated head tree (compare
  `git rev-parse <commit>^{tree}`), B's gated tree already contains all of it. Merge `main`
  into B with `git merge -s ours`, confirm the result's tree equals the gated tree, push it
  as a fast-forward, and merge. Never resolve such conflicts by hand after the gate ran:
  the hand-resolved tree is not the one you verified.
- **Do not run `git switch` (or anything else that writes `.git/config`) in several worktrees
  at once.** The worktrees share one config file. One collision left a worktree with the new
  branch's files staged and its HEAD unmoved, which looks like an uncommitted change.
  Stagger such commands, and check `git status` before acting on a worktree whose switch
  reported a lock error.
- **When `make check` keeps failing the same way on a change that cannot cause it, measure
  `main` before blaming load or the change.** Run the failing package alone, alternating the
  base and head commits with identical flags on the same machine. Four gate runs once died on
  the e2e package timeout with an unrelated test seconds in; the control showed the unchanged
  base at 506–639 s, so the suite itself had crossed Go's 10-minute package limit, and no
  quieter machine would have fixed it.
- **A message to an agent that is busy arrives only when it next waits.** Rulings and status
  reports therefore cross, and an agent can report "still waiting" after the answer was sent.
  Put the ruling in the message's first line, and ask the agent to acknowledge it.
- **Push by SHA with the variable in braces: `git push origin "${SHA}:refs/heads/<branch>"`.**
  In zsh, `"$SHA:refs/..."` applies the `:r` modifier to the variable and pushes a
  different refspec, or nothing. Confirm with `git ls-remote origin refs/heads/<branch>`
  before reporting the push.
- **Tear a worktree down when its work is done** (`git worktree remove`, then
  `git worktree prune`); an abandoned one keeps its build cache forever.

## Pruning leaked bundled-plugin cache entries

Before test runs were isolated from the operator's runtime directories, a test that
materialized bundled plugins could leave cache entries in the real cache root. Those
entries accumulate and nothing ever references them again. `tools/prune-bundled-cache`
lists them and deletes them only when the maintainer asks.

An entry is *referenced* when an installed host binary materializes it. The tool does not
recompute payload digests itself: for each host binary — every distinct `weft` on `PATH`,
or each repeated `--host-binary` — it runs `plugin list` against a throwaway cache
directory, then unions the entries those probes created. A probe that fails, or that
materializes nothing, aborts the run rather than pruning against a degenerate referenced
set.

The default dry run prints each unreferenced entry's path and a summary. Both modes
skip lock paths (`<plugin>.lock`) and in-flight extraction directories
(`.tmp-extract-*`). With `--apply`, the tool takes the materializer's kernel lock
through deletion. It reports busy candidates as skipped-locked and exits nonzero.
It preserves the lock files. `--cache-dir` must resolve to the materializer's v2
root. A missing cache root is a clean no-op. For the original cache, follow the
[legacy cleanup instructions](architecture/bundled-plugins.md#the-pipeline).

```bash
go run ./tools/prune-bundled-cache            # list unreferenced entries
go run ./tools/prune-bundled-cache --apply    # delete them
```

This is an operator command: no make target and no test invokes it against the real home.

Its deletion call reaches `RemoveAll` without materializing the own entry in the
monitored home. Binary reference probes use temporary caches. Tests isolate HOME
and WEFT_BUNDLED_PLUGIN_CACHE through `isolateCache`. During a wrapped gate a manual
deletion is foreign operator activity. A test-isolation regression here is an
explicit example of the checker's residual prune-without-own-materialization
class: validated foreign entry deletion can be excluded if the whole-run guard
is clear. No tool-name exemption is added. See the
[cache correlation rule](../tools/check-runtime-isolation/README.md#cache-content-provenance-and-whole-run-correlation).

## Agent instruction files

Agent guidance lives in `AGENTS.md` files: a short index at the root and one per package that
needs it. Codex and pi read `AGENTS.md` natively, and Claude Code reads it when a project has
no `CLAUDE.md`. **Do not add a `CLAUDE.md` anywhere in the tree**: in Claude Code's default
mode, one `CLAUDE.md` (or `CLAUDE.local.md`) between the root and the working directory makes
it ignore every `AGENTS.md` in the project. `.gitignore` excludes those names so one cannot be
committed by accident.

Keep each `AGENTS.md` short and pointing at full docs. Codex stops reading project
instructions at 32 KiB by default, counting every `AGENTS.md` from the root down to the
working directory, so the root index must stay small. Maintainer-local notes that do not
belong in the public record go in an untracked `AGENTS.local.md`; read it if it exists.

## Decision recording

Search knowledge first. For an unresolved project choice, follow
[the Claude Code helper recipe](../plugins/weft-sdlc/README.md#asking-the-operator)
when installed. Ask before turning to chat. Continue unblocked work and run
`check <pid>` when resuming that question. If the operator replies elsewhere,
use `record <pid>` to settle by ID and explicitly keep unrelated requests.
On weft-local the answer creates linked knowledge. Never duplicate it with
`weft knowledge decide`.

Without the helper, file `weft decisions request` with options and a
recommendation in the question. Save the ID for
`weft decisions await --request-id <id> --timeout-seconds 0`.
Only the operator decides. A cancelled or pending request grants no approval.
See [agent supervision](../sdlc-contract/docs/agent-supervision.md#processing-escalations)
for the receipt and the separate parked run procedure. For the test that
separates a lasting decision from a one-off approval, and where one-off approvals
go instead, see [agent supervision § Only decisions that outlive the release
belong in the knowledge base](../sdlc-contract/docs/agent-supervision.md#only-decisions-that-outlive-the-release-belong-in-the-knowledge-base).
Architectural decisions become [ADRs](adr/). Keep agent conclusions in repository
docs and designs.

## The weft repository is the exception

Weft normally sits below a team tracker: tickets carry features and team triage,
and a weft release is the implementation plan for one ticket. This repository is
the deliberate exception: weft is developed solo, there is no separate tracker to
sit below, and the project dogfoods its own task tools, so weft's own backlog,
releases and tasks live in weft. Do not generalise this arrangement to a team
using weft alongside a tracker.
