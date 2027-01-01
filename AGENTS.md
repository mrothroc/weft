# weft — agent quick orientation

A concise index for anyone, human or agent, changing weft. Each line states the fact
that bites and points at the full doc; read the doc before acting on the fact. The
detail behind this index is **[docs/maintainer-guide.md](docs/maintainer-guide.md)**:
critical rules, verification traps, weft's own task tools, deploys, worktrees. If an
untracked `AGENTS.local.md` exists beside this file, read it too: it holds
maintainer-local notes.

## Using Weft for the first time

If the user wants to use Weft on their project, **you operate Weft for them**.
Ask for the outcome and checks you need, handle task IDs and progress yourself,
and show the change and evidence. The user can also run the CLI directly.

1. Check `weft --version`. For a fresh install, prefer the
   [release binary](README.md#from-release-binaries) with the bundled local plugin.
   [Build from source](README.md#from-source) to test unreleased changes.
2. In the user's repository, run `weft docs get --topic first-use` for rendered
   commands. Reuse a matching project. Your first task needs no MCP setup or worker.
3. For unattended work, read `weft docs get --topic first-workflow`. Use a
   disposable repo for its deliberate failure. Check the recorded gate verdicts
   before reporting a retry.

With **v0.21.0**, list follow-up tasks with `weft tasks list --project-id <project-id> --status todo`
in an unbound checkout. For the `first-workflow` exercise, replace `working` with
`in_progress` throughout the process YAML. Start with `return 6 * 7` and ask
the worker to commit the broken version and the fix to `return 42` locally.

The rest of this file is for changing Weft itself.

## What weft is

A generic process runner and agent-orchestration platform. **Core owns no domain**:
storage, gates, tools, workflows and lifecycles come from plugins, and core routes to
the active one. SDLC vocabulary lives only in `plugins/weft-local/`, enforced by
`make lint-core-purity`.

"Core owns no domain" ≠ "core owns nothing". Core owns `.weft/quest.db` and
`.weft/daemon.db` (one SQLite DB per bounded context, linted by
`tools/lint-table-ownership`), and `core/worker` is the worker engine. SDLC storage
belongs to the active `storage` owner (weft-local: `.weft/sdlc.db`). The host has no
fleet-control client and there is no `weft c2` command. Full matrix:
[plugin-equivalence.md § Capability ownership boundaries](docs/plugin-equivalence.md#capability-ownership-boundaries).

## Facts that bite

**Architecture**
- **Poka-yoke: prevent foreseeable mistakes before their harmful effects.** Keep prevention,
  detection and advice distinct; reuse the existing owner and prove the boundary:
  [mistake-proofing.md](docs/architecture/mistake-proofing.md).
- **Ephemeral root trust uses a live host verifier with shared framing:** [attested lease roots](docs/architecture/attested-lease-roots.md).
- **Host SDLC infrastructure was deleted in v9.x.** Domain types and the SQLite store
  live under `plugins/weft-local/internal/`; read the `SchemaVersion` const, never a
  number in prose. When deciding whether host code can go, default to yes:
  [v9-entity-vertical-pattern.md](docs/architecture/v9-entity-vertical-pattern.md).
- **Plugin precedence: project-local > user-installed > embedded > bundled**, applied
  separately by discovery, component ownership and the capability registry:
  [bundled-plugins.md § Precedence](docs/architecture/bundled-plugins.md#precedence-three-mechanisms).
- **The host↔plugin protocol is `core/plugin/transport/`**; never reimplement framing.
  The daemon drives the SDLC plugin entirely over stdio, and every worker payload is
  decoded through its `daemonproto` decoder at both ends:
  [daemon-stdio-protocol.md](docs/architecture/daemon-stdio-protocol.md).
- **Daemon dependencies follow the daemon owner's declared trust, never credentials
  or `storage:cloud`**, and an owner change latches a restart-required error that no
  consumer may mask: [daemon-owner-bindings.md](docs/architecture/daemon-owner-bindings.md).
- **Dispatch resolves the ACTIVE workflow through the same loader as `workflow show`**
  (ADR 0009), and the plugin owns the status→state mapping (ADR 0015). `default` maps
  to `sdlc-contract/workflows/software-engineering.yaml`, not
  `plugins/weft-local/workflows/default.yaml`:
  [architecture.md](docs/architecture.md) § "Which definition a dispatch actually runs".
- **Gates:** bindings are validated against static declarations (`allow_unresolved`
  tolerates absence, it does not skip the check); an absent `on_unavailable` means
  escalate; the worker fails closed per binding; declaration ≠ callable handler; a gate
  cannot refuse before the first engine execution:
  [gate-authoring-surfaces.md](docs/architecture/gate-authoring-surfaces.md).
- **Compared SQLite timestamps use `core/timefmt.Format`, never `RFC3339Nano`**:
  [timestamp-encoding.md](docs/architecture/timestamp-encoding.md).
- **A worker lease is a token plus a generation, kept alive only by renewal**, and the
  worker's registration is one immutable binding per registration:
  [worker-lease-lifecycle.md](docs/architecture/worker-lease-lifecycle.md).
- **Both runners report through one `RunFinalizer`: one terminal report per lease**,
  and one lease-wide `RevisionBudget`, each guarded against a second owner:
  [runner-contract.md](docs/architecture/runner-contract.md).
- **weft-local has one store opener and one lazy handle** (`internal/storeinit`), and
  refuses schema-required fields before any handler:
  [boot-and-store-safety.md](docs/architecture/boot-and-store-safety.md),
  [parameter-consumption.md](docs/architecture/parameter-consumption.md). Task rows
  change only through typed commands and one compare-and-swap path:
  [task-mutation.md](docs/architecture/task-mutation.md).
- **One dispatch use case, two placements.** `pool` queues to a plugin worker; `adhoc`
  runs once in-process (`weft tasks dispatch --placement adhoc`) with host-owned lease
  authority and the same runner, gates and finalizer as the pool. Results are retained
  local branches and runs never push:
  [architecture.md § Dispatch and placement](docs/architecture.md#dispatch-and-placement).
- **Stages can carry their own engine, model and options, and continue an earlier
  stage's session** (`session_affinity`; `independent_of` for a separate reviewer head).
  Continuity lives in the run state record in `daemon.db`; both placements honour
  settings, pool through provider-fenced RunState writes; `--stage-range` is ad hoc
  only. Engines write declared
  outputs and the runner stores them through a plugin hook; engines never run weft for
  that: [stage-execution-settings.md](docs/architecture/stage-execution-settings.md),
  [stage-artifact-hooks.md](docs/architecture/stage-artifact-hooks.md).
- **Process evidence never presumes death.** A census row is dropped only when it is
  confirmed gone or provably foreign, and a drain is claimed only when it is proven:
  [execproc-cli-primitive.md § process census](docs/architecture/execproc-cli-primitive.md#observed-launches-and-the-process-census).
  `ProcessEvidence.Owned` is the residual roster plus leader anchor, not lifetime
  genealogy; only a complete absence census retires a descendant, never a birth mismatch.
- **An unproven engine drain holds its capacity slot, with no expiry.** Only the audited,
  revision-fenced `weft worker release-hold` frees it, and a dedicated workspace with
  unproven material is not reused:
  [worker-lease-lifecycle.md § Audited process-hold release](docs/architecture/worker-lease-lifecycle.md#audited-process-hold-release).
- **Every weft process enrolls in the maintenance intent journal before creating
  anything.** The journal lives under the effective runtime root and only denies;
  owner-store fences stay authoritative:
  [maintenance-intent-journal.md](docs/architecture/maintenance-intent-journal.md).
- **Reviewing a release that has already merged needs `--base-ref`**, or the reviewer
  gets an empty diff: [code-review-invocation.md](docs/architecture/code-review-invocation.md).
- **On weft-local, `designs review` never approves**; an independent reviewer records the
  verdict with `designs attest`: [plugins/weft-local/AGENTS.md](plugins/weft-local/AGENTS.md).

- **Plugin JSON objects carry serving identity; other shapes retain their contracts:** [cli-json-output.md](docs/architecture/cli-json-output.md).

**Verification**
- **Verification is proportionate: scoped checks for hand-backs and merges, `make check-full`
  once on the exact deploy commit**, and the cloud review is the design and code verdict:
  [maintainer-guide.md § Proportionate verification](docs/maintainer-guide.md#proportionate-verification).
  Read a gate's direct exit status from a clean detached worktree after `make build`
  ([why](docs/maintainer-guide.md#verification-traps)). There is no CI until the repo is public:
  Actions is not a gate, and a queued or refused run is no verdict. Hooks: `make hooks`.
  [CONTRIBUTING.md § Continuous integration](CONTRIBUTING.md#continuous-integration).
- **`verify-generated` observes a private snapshot and preserves working edits.**
  Coverage derives from the doc-region registry plus whole-file producer registrations;
  only explicit `make generate` writes artifacts:
  [guard-proof-inventory.md](docs/architecture/guard-proof-inventory.md).
- **A non-Go change under `plugins/*/` ships only after `make stage-bundled-package`**,
  and restaging preserves a built `bin/weft-local`; host-embedded docs need a
  rebuild instead:
  [bundled-plugins.md § bundled staging](docs/architecture/bundled-plugins.md#bundled-staging-the-drift-you-can-merge).
- **A check nobody has watched fail is not proven**:
  [mutation-proof-method.md](docs/architecture/mutation-proof-method.md),
  [guard-proof-inventory.md](docs/architecture/guard-proof-inventory.md). A passing
  control is not a detection. A panic probe
  measures "reached by a test", not "reachable":
  [reachability-proof-method.md](docs/architecture/reachability-proof-method.md).
- **A test never writes into the checked-out tree or the operator's `~/.weft`**: probe a
  temp copy, use `runtimeenv` in `TestMain`, and launch gates with a fresh per-run HOME
  via `tools/check-runtime-isolation/run-isolated`. The checker refuses the invoking
  account’s home and compares metadata across per-run `HOME/.weft`, skipping
  `runtime/workers` before stat. Alongside verified
  foreign-run targets, validated foreign-content weft-local cache entries qualify
  only with **no own-entry or unattributable cache write in the whole observed run**;
  either veto retains every cache delta. Missing own digest disables all cache
  exclusions. Pruning without own materialization (including the manual
  `tools/prune-bundled-cache`) and leaked non-tree fixture bundles remain foreign
  classifications when the guard is clear; HOME/.weft/auth.json alone is exempt
  (KB de517153):
  [maintainer-guide.md § Verification traps](docs/maintainer-guide.md#verification-traps) (KB b3b72b09).
- **Engine tests never rely on an installed agent CLI**; fakes under small deadlines use
  `executortest.WriteFakeEngine`. A host without agent CLIs is a valid gate host:
  [maintainer-guide.md § Verification traps](docs/maintainer-guide.md#verification-traps).
- **Toolchain:** follow CONTRIBUTING.md § "Local toolchain and linter recipe". Never
  `GOTOOLCHAIN=local` or an exported pinned `GOTOOLCHAIN=<version>`, never an ambient
  `gofmt`, never `--no-verify`.

**Tools and runtime**
- When documenting plugin behavior, verify the code in the repository that owns it and name the owning plugin in the document.
- **`weft code review`:** relative `--code-files` need an absolute `--root`; review
  related files together; a timeout, a stale-root refusal, or `NEEDS_REVISION` with zero
  findings from an exhausted budget is no verdict. A provider can truncate the escaped
  prompt diff without saying so, and its task reviews refuse stacked branches:
  [code-review-invocation.md](docs/architecture/code-review-invocation.md).
- **A PR that changes `core/` or `sdlc-contract/` ships the next unpublished version,
  but the merger assigns it.** Authors, engines included, leave the root module pins,
  `go.sum` and `tools/wirecompat/breaks.json` alone and say in the hand-back that a
  bump is needed; the merger pins it and tags the reviewed head. Tags never move:
  [maintainer-guide.md § modules](docs/maintainer-guide.md#the-core-and-sdlc-contract-modules).
- **On Linux, SQLite `busy_timeout` ends early under load**; never raise a timeout to cure an early
  `SQLITE_BUSY`: [sqlite-busy-waits-on-linux.md](docs/architecture/sqlite-busy-waits-on-linux.md).
- **Attribute a result to the binary, not the checkout** (`weft --version`); `make
  build` alone leaves the installed binary behind, and every MCP response carries a
  `daemon_freshness` block: [host-binary-staleness.md](docs/architecture/host-binary-staleness.md).
- **Deploy from the repo checkout via the CLI, never MCP**; never `force=true`;
  cancelled tasks do not block. For weft-local, review at the deploy commit with
  `--base-ref` set to the commit before the release’s first PR. Without
  `weft-review.yaml` a complete static pass suffices for code review. Require
  `attest` or a command reviewer in that file for independent review.
  HIGH or CRITICAL findings from even an optional reviewer block deployment.
  Only eligible HIGH findings allow audited deferral. The operator decides when to stop.
  Hold merges to `main` until the transition succeeds: the gate refuses a deploy checkout
  that is behind `main`:
  [maintainer-guide.md § Deploying](docs/maintainer-guide.md#deploying-a-release).
- **Several branches in flight: integrate, verify once, merge, then confirm `main`'s
  tree equals the verified tree**; stacked branches after a squash merge, and why parallel
  `git switch` collides:
  [maintainer-guide.md § Worktrees](docs/maintainer-guide.md#worktrees-and-parallel-agents).
- **Operator decisions** on weft-local start with a knowledge search, then
  `weft decisions request` for unresolved project choices. See
  [decision recording](docs/maintainer-guide.md#decision-recording).
- **Task-tool traps** (status-neutral `log_progress`, no `summary` on `tasks get`, every
  claim reports `authorship.outcome`):
  [maintainer-guide.md § task tools](docs/maintainer-guide.md#working-with-wefts-own-task-tools).
- **Never add a `CLAUDE.md` anywhere in the tree**: it makes Claude Code ignore every
  `AGENTS.md`. Keep this file small:
  [maintainer-guide.md § Agent instruction files](docs/maintainer-guide.md#agent-instruction-files).

## Build and test

```bash
make build   make test   make test-race   make test-e2e   make check
make generate                 # regenerate artifacts and sync doc regions; commit the diff
make verify-bundled-package   # staged bundled tree vs generator, plus the size cap
```

- `make check` covers all three `go.work` modules (via `check-modules`); `make test`, and
  `go build ./...` from the root, cover only the root module.
- Tests need the staged bundled binary (`make build` produces it); a clean checkout with only
  the placeholder fails many tests spuriously.
- `internal/app`, `internal/plugin` and the `test/e2e` tree run serialized (`-p 1 -parallel 1`);
  keep them that way. Per-component results are uncached only with `-count=1`.
- `SERIAL_TEST_TIMEOUT` defaults to 15m for these serialized packages. Ordinary recipes
  use `GO_TEST_TIMEOUT` (10m). A release needs no capstone of its own. Add one only for a
  boundary nothing cheaper reaches:
  [e2e-capstones.md § When a capstone is warranted](docs/architecture/e2e-capstones.md#when-a-capstone-is-warranted). Harness rules and
  observation traps: [e2e-harness.md](docs/architecture/e2e-harness.md).

## Where to read more

- [docs/architecture.md](docs/architecture.md) — full architecture.
- [docs/adr/](docs/adr/) — decision records. **A record that covers your question answers
  it**, and contradicting one needs maintainer sign-off. Read each record's `Status:` line
  rather than any summary of it here. Accepted ADR 0016 requires measuring expressibility
  on the real corpus before building a verification surface. ADR 0017 discusses
  overstated guard coverage but remains Proposed, not operator-ratified.
- [docs/architecture/](docs/architecture/) — one focused document per surface; the links
  above are the ones most often needed.

**Per-package orientation** — each file is short; read the one for what you touch:

| Package | Read before |
|---|---|
| `docs/AGENTS.md` | focused contracts, evidence for runtime claims, generated vs historical docs |
| `sdlc-contract/AGENTS.md` | canonical served topics, workflow sources and downstream delivery |
| `core/AGENTS.md` | anything in `core/` — a separate module; the timestamp rule |
| `core/executor/AGENTS.md` | what `Run` returns (refused reports, handled outcomes), checkpoint recovery, timeouts, teardown |
| `core/worker/AGENTS.md` | the worker loop, lease handling, workflow runner and resume — callers of that contract |
| `core/execproc/AGENTS.md` | subprocess running, observed launches and drain evidence |
| `internal/procidentity/AGENTS.md` | the host process identity and census probe |
| `internal/executor/cliexec/AGENTS.md` | CLI engine prompts and the one revision-feedback encoder |
| `internal/daemon/dispatch/AGENTS.md` | the dispatch use case, pool and ad hoc placement, the single-shot CLI path |
| `internal/daemon/adhoclease/AGENTS.md` | ad hoc lease authority: renewal, fencing, effect admission |
| `internal/daemon/runstate/AGENTS.md` | the run state record: session affinity, stage visits, range hand-off |
| `internal/mcp/AGENTS.md` | doc serving, error envelopes, "is this build current?" |
| `internal/freshness/AGENTS.md` | the host binary-freshness vocabulary — one source for every state and reason code |
| `internal/plugin/AGENTS.md` | discovery, precedence, ownership, the pinned daemon router |
| `internal/capability/AGENTS.md` | same-name capability resolution and the sovereignty report |
| `internal/cli/AGENTS.md` | the neutral daemon driver, worker startup, pluginproxy CLI, `weft gate run` |
| `internal/worker/AGENTS.md` | worker runtime paths, the registry and logs — kept apart from credentials |
| `internal/app/AGENTS.md` | boot, activation, the readiness probe, daemon bindings |
| `internal/config/AGENTS.md` | config resolution or the write path — per-key tier layering |
| `internal/pathutil/AGENTS.md` | confined file creation, the shared lock-file opener and its source guard |
| `internal/authconfig/AGENTS.md` | auth precedence — two layers resolving in opposite directions |
| `internal/quest/AGENTS.md` | the quest store — timestamp width matters |
| `internal/daemon/daemonproto/AGENTS.md` | the daemon wire contract and its decoders |
| `internal/daemon/escalation/AGENTS.md` | the daemon escalation store and its owner-migration maintenance |
| `internal/daemon/maintenance/AGENTS.md` | the maintenance intent journal: enrollment, intents, what a coordinator may conclude |
| `internal/sqliteguard/AGENTS.md` | storage-owner maintenance fences and migration metadata sessions |
| `internal/process/AGENTS.md` | dispatch and the workflow resolver (ADR 0009) |
| `tools/verification-go-test/AGENTS.md` | the verification gate's Go launcher, its build tags and the dispatch replay |
| `internal/scripts/AGENTS.md` | the guard scripts `make check` runs — exit-code contract, seam vs target |
| `plugins/weft-local/AGENTS.md` | the bundled plugin: required fields, parameter contracts, restaging |
| `plugins/weft-local/internal/storeinit/AGENTS.md` | the store's one opener and lazy handle |
| `plugins/weft-local/internal/releasecode/AGENTS.md` | release-scoped code-review evidence and its commit binding |
| `plugins/weft-local/gates/code/AGENTS.md` | the deterministic code-review checks and the scoped veto |
| `plugins/weft-local/internal/gates/AGENTS.md` | any gate change, refused transition, or design-scoring change |
| `plugins/weft-local/internal/storage/sqlite/AGENTS.md` | a migration, a table rebuild, or a storage test |
| `plugins/weft-local/pluginserver/AGENTS.md` | the stdio server, worker binding, lease authority, the completion lock |
| `plugins/weft-sdlc/AGENTS.md` | shipped skills and the tests that guard their content |
| `test/e2e/AGENTS.md` | any e2e or capstone work, and the known intermittent tests |
