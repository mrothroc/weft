# Per-stage execution settings, session affinity and stage ranges

A workflow can give each work state its own engine, model and adapter options. It can
also say which earlier stage's engine session a later stage continues, and dispatch
can run only a chosen range of stages. The decision record is
[ADR 0022](../adr/0022-stage-execution-settings-and-session-continuity.md); this page
is the working reference. The independent review stage built on it is described in
[independent-design-stage.md](independent-design-stage.md), and declared stage outputs
in [stage-artifact-hooks.md](stage-artifact-hooks.md).

## Declaring settings

A work state carries an optional `execution` block. Core treats state names and
actions as opaque, so this works for any workflow, not only the SDLC one. The schema
and its validation live in `core/process/definition.go` (`ExecutionSettings`).

To start a new `.weft/process.yaml` from the active workflow, run this from the
project root.

```sh
mkdir -p .weft
weft workflow show --project > .weft/process.yaml.draft &&
  mv .weft/process.yaml.draft .weft/process.yaml
```

The shell opens a redirect target before starting `weft`. Redirecting straight to
`.weft/process.yaml` creates or truncates the active override before it can be read.
`--project` preserves gate names and bindings and empties declarative gate bodies
for tier 1. Edit an existing override in place. If you rely on a tier-2 workflow's
stochastic or other gate configuration, edit `.weft/workflows/default.yaml` in place
to keep it. In the stock workflow, add an `execution` block with your `model` under
the `in_progress` state.

```yaml
states:
  - name: draft
    executor_action: compose
    execution:
      engine: codex
      model: <model>
      options: {effort: high}
      execution_timeout: 90m      # optional cap for each engine attempt
      session_affinity: draft      # this state anchors a session
  - name: inspect
    executor_action: inspect
    execution:
      engine: pi
      model: <provider/model:variant>
      independent_of: draft       # a different head, fresh session
  - name: apply
    executor_action: apply
    execution:
      engine: codex
      model: <model>
      options: {effort: medium}
      session_affinity: draft      # continues the draft session
```

- `engine` names a configured executor. `model` is passed verbatim, including pi's
  `:<variant>` suffixes.
- `execution_timeout` is an optional positive duration string, such as `90m`.
  It overrides the selected executor's `execution_timeout` in `daemon.yaml`, which
  overrides the daemon's top-level `execution_timeout` (default `30m`). Omission
  inherits; null, zero, negative and malformed durations are refused. A larger
  stage timeout can raise an inherited cap. Each engine attempt, including a
  revision, resumed turn or transient retry, receives its own resolved deadline;
  gates and the whole workflow do not share that timer. The timer starts when the
  engine is launched and stops once it has returned and drained
  (`executor.ExecutionLaunchAttemptContext`). The runner's external-effect
  baseline before the launch, and its post-attempt observation after it, sit
  outside the engine's budget. They are bounded per phase and per endpoint by
  `executor.ExternalEffectCheckOptions`, defaulting to
  `DefaultExternalEffectCheckTimeout` and `DefaultExternalEffectEndpointTimeout`,
  and an expiry there is the typed `ExternalEffectCheckError`, with no engine
  launched. An earlier caller/session deadline or
  loss of lease authority still stops execution. Adapters use that attempt's
  context and cannot impose an independent fixed process deadline.
- Implementation needs a longer limit than the 30m daemon default. An
  implementation attempt edits, builds and runs the repository's tests in one
  engine turn: an ad hoc codex implementation of a weft task committed correct
  work and was then cut by the inherited 30m default while still verifying it.
  For weft, use `2h`: the same day, one full `make test` on a lane VM took about
  45 minutes (2703 s), so running the suite, fixing a failure and rerunning it
  needs about 90 minutes, and the remaining half hour covers editing and
  building. Set it on the implementing executor in `daemon.yaml`
  (`execution_timeout: 2h` under its `executors:` entry), which works with any
  provider, rather than raising the daemon-wide default for every stage. A
  workflow may instead set it on its implement stages' `execution` block, but
  only for providers that serve the staged run contract: any stage `execution`
  block, even a timeout-only one, makes that stage need staged mode, so the stock
  workflow's `in_progress` stage carries none and stays dispatchable on legacy
  pool providers. When an attempt does hit its limit, the ad hoc diagnostic's
  `next_step` names the retained result branch and head commit, so committed
  work is recovered from that branch rather than redone.
- `max_revision_rounds` is an optional positive integer on a work state with
  declared outputs and an artifact hook. It counts acknowledged revision
  requests from that stage in the current run. A request at the limit or a
  second consecutive request with the same identified findings parks the task.
  The last preserved receipt supplies the question and evidence. The stock
  design review stage sets five. Both placements use the same rule, and every
  subsequent admitted rerun still spends a lease-wide revision credit.
  An execution timeout still applies to each engine attempt, independently
  of the number of revision requests.
- `options` is a string map that the adapter validates. Effort is an option, not a
  core field: the codex adapter reads `effort` and passes it as its reasoning-effort
  flag. The pi adapter refuses options and takes the variant in the model string. An
  option an adapter does not support is refused, never dropped.
- `session_affinity: <anchor>` continues the session recorded for the anchor state. The
  anchor must itself declare `session_affinity` naming itself.
- `independent_of: <anchor>` runs a different head in its own session and never
  touches the anchor's session. A state cannot combine the two.
- Settings are re-passed on every invocation, including a resume, because some engines
  drop model and options on resume.
- A staged codex or pi stage runs in a native session, so it needs a resolved model:
  the model is re-passed on every turn, including resume (ADR 0022 section 4).
  Both placements check reachable engine stages at dispatch when their engines
  resolve. A remote queue can defer baseline engine selection until the lease:
  the worker reuses the same check on the bound engine and frozen contract,
  refusing inline workflow leases before workspace provisioning with one typed
  Fail, `STAGE_MODEL_REQUIRED`, naming the stage (KB f29cbfbf). This also covers
  received redispatch leases; current host redispatch retains its earlier model
  and executor requirements. A name-only staged lease needs its provisioned root
  to load the definition, so its backstop runs after loading and before any
  engine or native session starts. Flat and legacy runs keep their behavior.
  To fix a missing stage model, pass
  `--model`, set `model` for the executor in `daemon.yaml`, or declare `execution.model`
  on the stage. The stock workflow declares affinity, so a stock codex or pi dispatch
  with no resolvable model is refused.

Validate a workflow with `weft workflow show`; it refuses what the loader refuses.

### Checkout-local stage overrides

Create `.weft/execution.local.yaml` at the project root used for dispatch.
For a workflow with work states named `draft` and `inspect`, this raises the
author's effort and switches the reviewer to another configured executor.

```yaml
stages:
  draft:
    options: {effort: high}
  inspect:
    engine: pi
    model: "provider/model:variant"
```

Check `git check-ignore -v .weft/execution.local.yaml` before use. This
repository's `.weft/*` rule covers the file. Other projects should ignore it
locally or in project rules. The settings apply to everyone using that checkout.
Keep secrets out of the file. They would appear in diagnostics and frozen requests.

The shared project loader selects and validates tier 1 (`.weft/process.yaml`),
using tier 2 (`.weft/workflows/default.yaml`) only when tier 1 is absent.
The local file then overrides individual keys on that selected workflow.
An invalid tier 1 still fails. A local file without a project workflow fails too.
Remove the file to restore tracked settings for new dispatches.

Use one regular YAML file with one nonempty `stages` mapping. Each name must
identify an existing nonterminal state with an executor action. Only `engine`
(nonblank string), `model` (string) and `options` (string keys and values)
are allowed. Quote numeric and boolean strings. Each entry must supply at least
one setting. Duplicate keys, aliases, nulls and unknown fields are errors.
You cannot change states, transitions, gate bindings, session affinity,
independence, timeouts, fallbacks or other workflow policy here.

Options merge by key. Omitted values inherit the tracked stage settings even
when switching engines, so check that the model and options suit the new
adapter. An explicit empty model counts as supplied and still undergoes model
validation. The resulting stage settings have the usual stage precedence over
applicable run and executor defaults. Fallback behavior stays unchanged.

`weft workflow show` writes the original workflow to stdout. On stderr it
identifies the selected tier and lists each local value with its source, for
example `state="draft" execution.options["effort"]="high" source=".weft/execution.local.yaml"`.

Both ad hoc and pool dispatch freeze these choices separately from the original
workflow bytes. The worker uses the submitted snapshot, so the file need only
exist in the dispatch checkout. Replay keeps that snapshot. Range handoff and
parked continuation require matching choices. Workflow digests and landing
verification still use the original bytes.

Patched runs use settings contract v2 with the existing staged runtime.
For pool use, upgrade the provider and workers first. The provider must
acknowledge `stage_overrides_version: 1` and grant patched jobs only to workers
registered with support. There is no legacy downgrade for these jobs.
Named placements currently refuse overrides.

### Oversized Codex native output

Weft's Codex adapter limits native JSON records to 1 MiB before the terminating
newline. For an oversized `item.completed` record with a recognized
`command_execution` header within the first 16 KiB, the adapter streams past
the contents of `aggregated_output` and validates the remaining record. The
session, final agent message, and turn completion can then reach the normal
stage and gate path. The run observation includes one best-effort
`native_stdout_omission` event per affected invocation with the record type,
field, count, and limit. Oversized control or unrecognized records fail with
`NATIVE_OUTPUT_TOO_LARGE`. Malformed records fail with `NATIVE_OUTPUT_INVALID`.

## Effective per-stage provenance in ad hoc results

The ad hoc result's existing `engine_provenance` object and text line keep their
run-default meaning: the dispatch executor, its adapter and the model resolved
from `--model` (or that executor's configured default when `--model` is
omitted). They describe the run's baseline selection, not a stage that
overrode it.

Each executed stage visit additionally reports its effective selection as
`stage_provenance`: in the JSON result one entry per executed stage with
`stage`, `engine`, `model` and `source`, and in the text result one additional
line per executed stage:

```text
stage_provenance stage="<state>" engine="<executor>" model="<model>" source="<source>"
```

`source` is `stage` when the state's workflow `execution` block supplied the
setting, `.weft/execution.local.yaml` when the checkout-local override did,
`--model` when the stage inherits the dispatch model, and `executor-default`
when it inherits the executor's configured model. A stage with no stage-level
setting therefore reports the same model as `engine_provenance` with source
`--model` (or `executor-default`). The per-stage entries are observations of
what ran; they do not change `engine_provenance` or the run-state record.

## Where continuity lives: the run state record

Before the run event log exists, each run keeps one versioned record in the source
project's `.weft/daemon.db` (`run_states`, owned by `internal/daemon/runstate`). It
holds the session id recorded for each affinity anchor, every stage visit with its
selected engine, actor and outcome, and the hand-off a later range can import.
Writes go through the lease-guarded writer, so a stale acquisition cannot change it.

A run that ends terminally closes any visit still in flight as `aborted`, so a closed
record never shows a stage as running.

Continuity across separate dispatches works by import: a later range of the same task
is a new run that imports the predecessor's affinity sessions and outputs, with
provenance, before any engine effect. It never revives the old run's authority or its
gate passes. Mismatched owner, task, scope, author or definition, an ambiguous
predecessor, or a missing expected session each refuse with a typed reason before the
engine runs. The codes are defined in `internal/daemon/runstate` and
`core/worker/workflow_execution.go`.

When a recorded session cannot be resumed, the run escalates. It never silently
starts a fresh session for a stage that declared affinity.

Native sessions are retained outside the workspace, in one directory per run under
`<source>/.weft/run-sessions/`. A run ID is opaque and may be minted by any internal
caller, so it is never joined into a path: `core/executor.RetainedSessionDirectory`
derives the directory name, keeping a canonical lowercase UUID as it is (so every
dispatch-minted run keeps its existing path) and mapping any other ID to a hash.
The run ID itself stays the identity everywhere else. `runstate.NewWriter` refuses a
context whose session directory is not exactly that derivation. Native preparation
recomputes it from the trusted source root and run ID, and walks it
descriptor-relative without following symlinks before creating anything. A
historical session recorded under any other directory is refused for inspection
rather than migrated or searched for. That includes a raw directory from before this
encoding.

## Engine resolution

Both placements resolve engines from one catalogue: built-in executor profiles plus
the resolved daemon configuration's executor definitions. Built-ins need no
`daemon.yaml` entry. A configured name may alias a registered adapter. Workflow
stages and runs without a workflow use the same resolution rule; pool's existing
stage-settings restrictions below still apply.

A daemon definition replaces the **entire same-name built-in execution recipe**.
Omitted execution fields do not inherit the built-in's values. If a declared
adapter or binary cannot load, execution initialization refuses with typed
`STAGE_ENGINE_UNAVAILABLE`; it never silently restores the built-in or advertises
a partial configured set. Worker startup returns that refusal before registration;
app execution initialization retains it for local enqueue and ad hoc admission
before effects. Unavailable optional built-ins that were not declared can still be
skipped. Repair or remove a broken definition and reconstruct the execution registry.

Named capabilities and automatic inventory are separate. Foreground inventory
contains the successfully loaded canonical built-in names; a daemon-only alias
is available by explicit name and does not change omitted-executor selection.
Worker inventory contains only the resolved daemon executor definitions, including
normal defaults and presets. Worker capacity, advertisements and scheduler selection
use that inventory. Undeclared built-ins never clamp its capacity or become automatic
candidates. Scheduler selection retains unspecified order among eligible entries.

An omitted executor uses the sole foreground inventory engine, otherwise refuses
with typed `EXECUTOR_REQUIRED` and the available inventory names. A received worker
lease with an empty engine also refuses, even with one eligible engine. A nonempty
unknown name refuses with `STAGE_ENGINE_UNAVAILABLE`; local admission also names
that executor and the available explicit-name capabilities in its diagnostic.

A worker can execute an available built-in named by an authorized received lease
without advertising it. The existing worker-wide `MaxParallel` bound applies; its
stock built-in limit does not introduce another per-engine lease limit. Ordinary
pool routing still requires declaring the engine in that worker's configuration.
Named resolvability alone is not a fleet-routing advertisement.

Each invocation starts with the selected engine's frozen defaults, then applies
contract model/options for the baseline engine only, then stage model/options.
Stage options merge by key presence; an explicitly empty model is preserved.
Changing a stage's engine does not carry the baseline engine's overrides into it.
Defaults are captured per dispatch; registered engine identities and adapters are
initialized with the process. A new alias or changed adapter requires registry
reconstruction; a missing or mismatched binding refuses before the engine runs.

## Codex sandbox and approval

Weft passes `-c approval_policy="never"` to every unattended Codex turn.
Weft owns approval policy. An approval request made after a sandbox denial
is refused, including when the operator's Codex config requests approval.

Weft also passes `-c sandbox_mode="<mode>"` on every `exec` and `exec resume`,
in the worker and in-process adapters, including ad hoc runs. The mode comes
from the selected Weft executor's `sandbox` setting. An empty setting selects
workspace-write, an invalid setting refuses launch, and danger-full-access
requires an explicit setting. Resume uses the current invocation's resolved
mode. The common config spelling works on both commands.

Before handing over a prompt, Weft runs a bounded `codex --version` against
the selected executable. Codex must report at least 0.172.0. Weft caches
parsed version results by executable path, modification time and file identity.
A configured wrapper must forward the version check and engine arguments
faithfully. The minimum-version check accepts later versions, with the accepted
risk that a future Codex could rename or drop either config key.

The release lane's `codex-0.172.0-policy-probe.txt` (2026-11-30) records the
effective-policy headers under an operator config with approval set to
`on-request`. With Weft's overrides, fresh execution reported approval
`never` and sandbox `workspace-write`, and resume reported approval `never`
and sandbox `read-only`. Both controls without the overrides reported
approval `on-request`. Automated launch tests record argv with fake Codex
executables.

The sandbox selection preserves the bounded managed Git grants below. Managed
turns register `weft mcp --docs-only`, which skips maintenance enrollment like
`weft docs list` and `weft docs get`. A nested `weft tasks get` still
[enrolls in the maintenance intent journal](maintenance-intent-journal.md#where-it-lives).
It needs the directory for both locking and atomic index replacement.

### Journal access in a workspace-write lane

The default `~/.weft/runtime` works because the journal grant covers only
`~/.weft/runtime/maintenance`. To override the runtime, select a private
physical `WEFT_RUNTIME_DIR` outside the checkout, Git metadata and login
directories before starting the host. Use the same runtime for the whole lane.
Refresh the session token before launch. A refresh inside confinement cannot
save credentials. Leave claims and status changes to the executing lane or
runner outside the engine. This is a lane convention.

On managed ad hoc Codex turns the host creates or verifies the owned 0700
`maintenance` child before configuring the sandbox. It checks the canonical
path separately from Git. Only this directory gains journal write access.
The runtime parent, workers and login files stay outside the grants. Both
implicit temporary roots are disabled, including when the runtime is under
`/tmp`. The verified private scratch leaf remains writable explicitly. The
shell gets the host runtime selector and the turn's temporary paths on legacy,
fresh and resumed launches. Follow the
[manual lane brief](../maintainer-guide.md#sandboxed-codex-lane-brief) for
equivalent settings and platform checks.

## Managed Git writes with Codex

A managed workspace must finish with the engine's own clean commit. The host
never commits the engine's edits; `CaptureWorkspaceResult` still refuses tracked
or untracked changes. Codex's `workspace-write` adapter grants the Git directories
needed by that invocation through
`-c sandbox_workspace_write.writable_roots=[...]`, on both fresh and resumed turns.
It resolves them from the current managed acquisition, including when a resumed
session now runs in a successor workspace. Saved sessions and task-supplied paths
cannot authorize a grant.

The four Git roots are:

| Root | Why needed and what it exposes |
| --- | --- |
| This run's actual `<common>/worktrees/<git-registration>` directory | Index/lock, commit message and private HEAD/reflog bookkeeping. Exposes this entire private admin directory, including its Git pointers, but no sibling worktree admin directories. The registration name comes from Git, not the workspace ID. |
| `<common>/objects` | New blob/tree/commit objects and temporary files. Exposes the shared object store, including existing objects, packs and object lookup metadata; this can affect other branches' integrity. |
| `<common>/refs/heads/weft/lease` | The branch `weft/lease/<workspace-id>` and its adjacent atomic-update lock. Exposes sibling loose lease refs as well. |
| `<common>/logs/refs/heads/weft/lease` | The branch reflog and its bookkeeping. Exposes sibling lease reflogs as well. |

Under the current layout, all lease branches share the `weft/lease/` parent
in both refs and reflogs. Git's atomic ref update writes a sibling `.lock` file
and renames it into the containing directory, so the grants include those shared
parents rather than only the branch and reflog files. This shared object-store
and sibling lease-ref/reflog exposure is an accepted bound, not isolation of every
run's Git data. Per-run ref namespaces and per-run object isolation are proposed
follow-up work.

The adapter's Git grants exclude the whole common directory, the source working
tree and its ancestors, and any root overlapping `~/.weft`. Git metadata may
live below the source checkout's `.git`; that does not grant the source working files. It
validates the private registration's backlink and refuses redirected or mismatched
locations before launch, without falling back to a wider parent. These are
launch-time identity checks, not continuous protection against an external writer
replacing directories afterward.

On macOS, the adapter refuses managed writable roots (including the workspace
root) containing double quotes, backslashes, Unicode control characters or line
separators before launch with a typed `UnsafeWritableRootError`: Codex's Seatbelt
generation mishandles quotes, and backslashes and controls are conservatively
excluded until their access behavior can be verified; spaces and `é` remain allowed.

The grant is rebuilt per invocation through the existing execution context and
is not stored in shared adapter configuration. It applies to all three Codex
recipes: native sessions, legacy in-process execution and legacy worker execution.
Non-managed invocations, other engines and explicit `read-only` or
`danger-full-access` recipes retain their existing behavior. Git administration,
hooks, signing and maintenance do not justify widening this grant.

The shared CLI engine launcher sets `maintenance.auto=false` through counted Git
configuration. Engine Git commands skip implicit maintenance, including ref packing,
garbage collection and reflog expiry. Operator Git commands and scheduled maintenance
outside engine launches can maintain the source repository. After a successful commit,
affected Git versions can still print
`error: Unable to create '<common>/packed-refs.lock': Operation not permitted`.
This is a known Git bug in post-commit `AUTO_MERGE` cleanup, fixed upstream in
[`d8e4585822`](https://github.com/git/git/commit/d8e458582219ef786545ce7c083595c5ec91d5d3).

### Go tooling caches for ad hoc Codex

Managed ad hoc Codex turns in `workspace-write` get two additional writable
leaves after host maintenance enrollment. This applies to legacy, fresh native
and resumed native turns. Weft sets `GOCACHE` and `GOLANGCI_LINT_CACHE` in the
launch environment and in Codex's shell environment overrides, so the engine's
commands and Git hooks use the same paths.

- `GOCACHE` uses `<runtime>/codex-go-build`. Managed ad hoc Codex runs on the
  same local runtime root reuse it. Go validates cache contents differently
  across read paths and accepts an action-to-output mapping from the writable
  cache. A writer can influence another run's build artifacts or test results.
  Use separate runtime roots for different trust boundaries. Host verification
  uses its own cache environment. See [managed verification caches](verification-pipeline.md#managed-verification-caches).
- `GOLANGCI_LINT_CACHE` uses `golangci-lint` inside the invocation's private
  `TMPDIR`, under `<runtime>/codex-engine-tmp/`. Weft discards this allocation
  after confirmed drain and retains it when drain is unproven. Every attempt
  gets a fresh allocation.

The engine uses the existing module cache read-only and needs the toolchain and
modules prewarmed on the host. A custom `GOMODCACHE` path requires an explicit
executor `env_allowlist` entry. For launches without managed cache injection,
ambient `GOCACHE` and `GOLANGCI_LINT_CACHE` also require explicit entries.
Managed cache paths take precedence over admitted ambient values. The cache grants do not authorize the runtime root or journal. The private
scratch and journal grants above are independent. Other
placements, engines and sandbox
modes keep their existing cache behavior.

## Placement

Both placements honour per-stage settings, session affinity and declared artifacts
through the same staged runner. A run is staged when its lease carries the v1
or v2 settings contract and the runtime serves it. Dispatch freezes that contract from the
attempt's config snapshot with one builder for both placements
(`executionSettingsContract` in `internal/daemon/dispatch/pool_execution.go`), so a
replay reuses the recorded request rather than current defaults.

A pool acquisition gets its RunState port, stage-identity resolver and, when the
provider serves it, the artifact hook from a per-acquisition factory
(`runcomposition.PoolCapabilityFactory`), invoked after the bootstrap renewal and
before provisioning. Each RunState write is the private `worker_run_state`
operation, served inside the provider's lease mutation: the provider writer is held
across the RunState commit, and the lease clock is sampled again after the RunState
writer wait, so an acquisition that expired or lost its generation while waiting
writes nothing. The two databases do not commit atomically; a failure after the
RunState commit is reported as `RunStateRecoveryError` and is never resent.

Pool enqueue asks the selected provider (`run_contract`) whether it serves staged
execution, RunState and pool artifact hooks before any task, session or upload
effect. A provider that does not keeps the legacy contract, so ordinary starts of a
workflow that declares settings or outputs elsewhere stay runnable there:

- the request is refused (`EXECUTION_CONTRACT_UNSUPPORTED`) when its start state, or
  any stage it cannot avoid on its forward corridor, carries settings or declares
  artifacts, or when explicit executor options require settings;
- a legacy run that reaches such a stage anyway is refused at stage entry, before
  that stage's engine runs. Earlier stages may already have run, so such a run can
  end partially executed, with a typed refusal.

A placement with no staged runner keeps `EXECUTION_PLACEMENT_UNSUPPORTED`. The
artifact hook is required up front only for the start state or an unavoidable
stage, in either placement; any other artifact stage it reaches is refused at entry
if the hook is absent. One selector serves all of these,
`RequiredAdmissionStages` in `core/executor/stage_requirements.go`; add any new
required-stage condition there rather than beside it. Pool stage ranges and
cross-run import remain ad hoc only.

## Stage ranges

`weft tasks dispatch <task> --placement adhoc --stage-range ENTRY..END` runs only the
stages from `ENTRY` up to, but not including, `END`, and stops on arrival at `END` with
`outcome=range_completed` (exit 0). The range must be a unique forward corridor through
the graph: `core/process/forward_corridor.go` (`ForwardCorridor`) decides that, and an
edge counts as a back-edge when its target dominates its source from the initial
state or when the target is claimable and declares the source as its `claim_target`.
A claim-return edge closes the claim loop rather than adding a forward route. An
ambiguous range refuses `RANGE_AMBIGUOUS` before any effect. The other range
refusals are defined in `core/worker/workflow_range.go`. A range never waives an
approval precondition: implementation-only entry still needs current approval evidence.

## Revision feedback

When a gate or an artifact hook sends a stage back, its findings, with severity, and
any human resume decisions reach the engine through one channel: the lease's revision
record, rendered by `internal/executor/cliexec` (`RenderFeedbackData`) as one delimited,
escaped data block on every CLI engine path. Before this existed, the revision was
written to the lease and never rendered, so engines retried blind. Do not add a second
rendering path for a new engine; route it through the encoder.

Runner-owned limits travel the same paths: this attempt's deadline (with time
remaining at render) and the revision rounds used and remaining reach every engine
prompt through `internal/executor/cliexec`'s sibling renderer `RenderLimitsData`
(`AppendRunnerData` on text prompts, applied exactly once by structure: opencode and pi
pass `BuildQuestPromptBody` and `buildSpec` owns the only append on that path; a rendered
section on the JSON wire, because the field is not serialized). It reads the runner's own
context deadline and lease revision budget, so no prompt recomputes the configured
timeout. The deadline is the per-attempt
cap the runner armed for this attempt, not the stage's total time; the runner arms a
fresh cap for every attempt, including after a resume. When the lease is a workflow —
whose executing stage may set `max_revision_rounds` below the lease-wide budget — the
revision line is qualified (`Revisions: N used, M remaining across this lease; this
stage may set a lower limit`) because the executing stage is not visible to
composition and the lease-wide count could overstate what remains.

## Known limits

- Resume settings do not classify a failure. Only an adapter's typed resume
  refusal reports `SESSION_RESUME_UNAVAILABLE`; native model/output/identity
  failures and unconfirmed process drains retain their own reason and bounded
  explanation in the escalation and aborted run-state visit. Ordinary engine
  failures still select Fail. An aborted visit is not a completed stage output.
- A successful native turn does not prove its process tree drained. Unresolved
  census/identity evidence remains fail-closed. Before this distinction existed,
  long codex runs that finished their turn but failed drain confirmation were
  reported as failed resumes.
- Failed and escalated managed runs report an observed committed branch head,
  including when inspection files remain dirty. This is a partial result, not
  clean completion or permission to resume/clean. Observation is bounded inside
  terminal preparation; an invalid or unreadable ref carries an observation
  diagnostic instead of a fabricated head. A later external ref move is possible.

- Context transfer to a new engine within an affinity and capacity fallback across
  models belong to the stage-execution release (ADR 0022 sections 8–9).
- A task that ended `escalated` cannot be moved back to `needs_design` by a status
  update. Its legal next states come from the workflow (`weft workflow show`); to rerun
  a design stage from scratch, use a fresh task.

## Ad hoc dispatch timeout

`weft tasks dispatch --placement adhoc --timeout 90m` sets one wall-clock
deadline from execution preflight, before provisioning, through terminal
selection. All stages, engine attempts, revisions, waits and gates share it.
Dispatch preparation has a separate budget. Each attempt also has its own
`execution_timeout`. Process termination, drain checks, terminal delivery
and cleanup can extend command latency.

Admission checks that the largest single gate request fits. Each declared
request includes evaluation time plus admission and response allowances.
With the flag omitted, dispatch takes the larger of the configured fallback
and the largest gate request limit, adds `AdhocDerivedTimeoutMargin` (one
minute), and reports the effective duration and source.

At worker load and before **each evaluation**, including a repeat after
review, the full request limit must still fit. Only elapsed time is spent.
For a 77-minute request, a 90-minute run leaves 13 minutes for everything
before the last start. A gate-derived 78-minute default leaves just one
minute before the first start. Budget for all work preceding each gate,
including earlier evaluations and expected fixes.

If the window no longer fits, a confirmed failure reports
`GATE_RUN_BUDGET_EXHAUSTED` (exit 5), the gate, required and remaining
time, and a suggested `--timeout` based on elapsed work plus one request.
Allow extra time for further revisions. Actual run expiry reports
`run_timeout` and a shorter attempt expiry reports `execution_timeout`
(both exit 5). Cancellation and lease loss keep their own outcomes.

Inspect partial commits and `weft workspace recovery-list` before retrying.
A fresh dispatch starts from the selected source HEAD and can repeat work.
Follow any binding recovery instructions first. For a stored task, check its
claim and status before using the suggested restoration command. Skip that
command if already claimable.

## Pi execution evidence

The configured pi executable or wrapper must support `--mode json`, including
`agent_settled`. The adapter counts assistant `message_end` records from the
current subprocess. The counted stop reasons are `stop`, `toolUse` and `length`.
A length-limited response still proves one completed provider request. Result
retention and workflow gate validation independently govern work completion.
The final assistant message supplies the text consumed by progress, failure
excerpts and the existing no-change gate.

A settled stream can prove an explicit count of zero. An incomplete, aborted
or undecodable stream leaves the internal count absent. Each v1 invocation on
the wire requires a count, so the worker withholds Complete when a required
count is absent. The structured classifier reports a typed failure even when
the process exits zero. It uses the existing Fail method and keeps the raw
provider error out of the report.

A worker advertises evidence v1 under the configured engine profile name.
Each acquisition assigns a fresh ID to each launch and selects the last visit
for every required work stage. A resumed session retains its context and
supplies a new launch stream. An old launch or saved gate output supplies no
count to its successor. A validated no-change Complete still carries its
retained Git reference and current execution evidence.
