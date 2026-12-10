# ADR 0022 — Per-stage execution settings, engine-session continuity and context transfer

- **Status:** Accepted; operator-ratified 2026-10-22. Sections 1–6 and 10 shipped in the Ad hoc orchestration release (see the amendment at the end); sections 7–9 remain the decided plan for the run-log and stage-execution releases.
- **Date:** 2026-10-20
- **Decider:** proposed by the Ad hoc orchestration release's stage-execution lane; operator decisions KB `fe5faec8`, KB `2f25c7f8`, KB `361d704c` and KB `c291c274`
- **Related:** [ADR 0001](0001-design-primer-authorship-continuity.md) (authorship continuity, including its amendments), [ADR 0009](0009-active-project-workflow-dispatch.md) (active workflow), [ADR 0015](0015-plugin-owns-status-to-state-mapping.md) (plugin-owned start-state mapping), [ADR 0019, Amendment 1](0019-execution-model-and-placement.md#amendment-1--a-self-hosted-fleet-placement-and-a-new-order) (execution model and release order), [ADR 0020](0020-run-identity-and-dispatch-placement.md) (run identity and placement), [ADR 0021](0021-run-event-log-and-resume.md) (run log and recovery; Accepted 2026-10-25)

## Context

Authorship continuity requires the head that builds and defends the design's
reasoning to carry it into implementation. An intervening independent reviewer
must neither become that author nor replace the author's session context.
[ADR 0001](0001-design-primer-authorship-continuity.md) establishes the authorship
rule; native session continuity supplies its preferred context transport.

KB `fe5faec8` records the operator's observation that resumed codex turns do not
inherit model/config selections: each turn must explicitly pass the model and
phase effort. KB `2f25c7f8` requires an ordered capacity fallback after two
consecutive capacity failures or approximately thirty minutes blocked, preferring
the same session. These are supplied operator observations and decisions, not
new measurements of an installed engine by this ADR.

KB `361d704c` makes the run log the eventual source of execution truth.
KB `c291c274` and ADR 0019 Amendment 1 place Ad hoc orchestration before the run
event log release F. Native session continuity and ranged dispatch therefore need
durable state before F. Log-derived context transfer and capacity fallback remain
Stage execution E work. This ADR decides their semantics without implementing
them early.

### Current source facts

The following facts were rechecked at source revision `25a6b869c`. They describe
the starting implementation; the types and fields introduced under Decision are
proposals, not existing functionality.

| Current fact | File:symbol evidence |
| --- | --- |
| Work-state metadata has action and prompt fields but no per-state execution block. The workflow runner creates one engine from the lease before traversing states. | `core/process/definition.go:State`; `core/worker/workflow.go:WorkflowRunner.runWorkflow` |
| Executor configuration has model and process arguments, while the daemon definition has no options map. Registry creation copies configuration and accepts a model override. | `internal/executor/registry.go:ExecutorConfig`; `internal/daemon/config.go:ExecutorDefinition`; `internal/executor/registry.go:ExecutorRegistry.Create` |
| The lease contract has a model but no executor-options channel. Local queue conversion deliberately excludes dispatch-provider options. | `core/executor/runtime.go:TaskContract`; `internal/daemon/dispatch/queue.go:LocalQueueSpecFromRequest` |
| Codex command construction starts fresh execution and has no resume-session input. The pi worker argument builder passes a configured model verbatim. | `internal/executor/codex/executor.go:workerArgs`; `internal/executor/codex/executor.go:CodexExecutor.Execute`; `internal/executor/pi/workeradapter.go:buildWorkerArgs` |
| Gate checkpoints contain task/acquisition identity, one serialized stage output and gate progress, without an affinity map or workflow session record. Workflow checkpoint saving is optional and best-effort. | `core/executor/checkpoint.go:GateCheckpoint`; `core/worker/workflow_checkpoint.go:WorkflowRunner.saveWorkflowCheckpoint` |
| Ad hoc submission constructs its run-once configuration without a checkpoint store. Finalizer retention clears configured gate checkpoints when cleanup authority permits. | `internal/daemon/dispatch/dispatch.go:PreparedDispatch.Submit`; `core/executor/run_finalizer.go:RunFinalizer.retain` |

Consequently, “put the session ID in the existing checkpoint” is insufficient:
it would neither supply durable ad hoc state nor preserve continuity after a
completed range. Required run-state persistence is real downstream work.

## Decision

### 1. Declare settings per work state

Add an optional `execution` block to a work state. Core treats state names and
executor actions as opaque workflow vocabulary. This neutral example expresses
an author, an isolated intervening invocation and a continuation:

```yaml
states:
  - name: draft
    executor_action: compose
    execution:
      engine: author-engine
      model: primary-model
      options: {model_reasoning_effort: high}
      session_affinity: draft
      context_transfer: run_log
  - name: inspect
    executor_action: inspect
    execution:
      engine: reviewer-engine
      independent_of: draft
      # No session_affinity: fresh session for this visit.
  - name: apply
    executor_action: apply
    execution:
      engine: author-engine
      model: primary-model
      options: {model_reasoning_effort: medium}
      session_affinity: draft
      context_transfer: run_log
```

`execution.engine` selects a configured executor. `execution.model` is an opaque
model string. `execution.options` is a string-to-string map whose meaning and
validation belong to that adapter. Effort uses an adapter option, such as
`model_reasoning_effort`, rather than a competing core effort field. Preserve pi
model values, including `:<thinking>` suffixes, verbatim. Refuse unsupported
explicit options rather than dropping them.

Resolve settings for every invocation, including revisions: selected executor
defaults, then lease overrides for that executor, then state model/options,
then an activated fallback entry's overrides. A lease model/options override
targets the baseline engine only; selecting a different state engine must not
leak the baseline engine's settings into it. Snapshot defaults for referenced
executors at admission so queued work cannot silently adopt later configuration.
Merge options by key presence: an empty map inherits; an empty string is a
literal adapter-validated value. No deletion token is introduced.

Omitting `execution` preserves baseline selection and adapter argv. Artifact
declarations compose alongside execution metadata and remain the responsibility
of the plugin-owned artifact hooks; execution settings introduce no domain
artifact type into core. Active definition selection, original workflow bytes
and plugin-owned status mapping remain governed by ADRs 0009 and 0015.

### 2. Carry OPTIONS through the execution contract

Introduce `ExecutorDefinition.Options` (`options` in daemon.yaml) and
`ExecutorConfig.Options`. Add `executor_options` to `EnqueueContract` and the
lease's `TaskContract`, distinct from `provider_options`. Add `executor_defaults`
to both contracts: a map of referenced executor names to resolved adapter
identity, model and options. These are proposed additions to the configuration
and lease contracts.

Preserve this OPTIONS channel through admission, local queue translation, queue
payload, worker lease conversion/decoding, shared run composition and adapter
creation. Ad hoc execution receives the same snapshot directly. Dispatch-provider
options retain their separate meaning and ad hoc restrictions; process `Args`
is not a substitute for the OPTIONS channel or a shell-fragment transport.

Create adapters with a per-invocation settings value and copied maps. Bind the
invocation to state, visit, run/attempt and current authority; never mutate the
parent lease or shared registry configuration to change a stage's engine.
Unknown or unavailable executors refuse before that engine's effect.

Negotiate an execution-settings capability/version across host and provider
peers. A peer unable to honor explicit settings must refuse before execution,
not accept and ignore fields. Preserve absent/null-lease compatibility and
legacy absent-field argv. External executors may run fresh when continuity is
not required; required resume needs negotiated session support, not an assumed
extension of their existing protocol.

### 3. Key native continuity by declared affinity

`execution.session_affinity` names an exact work-state anchor. The anchor
declares its own state name; its dependents declare that same name. The lookup
key is this **declared affinity, not stage adjacency**. Reject unknown/non-work
anchors, indirect chains, cycles other than the anchor's self-declaration, and
ambiguous declarations.

A self-anchor creates its initial native session only when no prior record is
expected. Every re-entry uses its existing entry. A dependent reached without
the required anchor record refuses `SESSION_AFFINITY_MISSING` before engine
execution; graph reachability does not prove the anchor ran. Omitting affinity
creates a fresh session per visit and publishes no affinity entry. It never
means “continue the previous stage.” Legacy workflows acquire no implicit
resume requirement.

In the stock software-engineering workflow, the author work state anchors the
session and implementation continues that anchor.
The independent design-attestation reviewer stage is a different head in its own session:
`execution.independent_of` names the author's anchor and the reviewer declares
no `execution.session_affinity`. It never overwrites the affinity's session id.
It can use the same engine with a distinct native session, but must have a
different authenticated principal. A different model or producer label alone
does not establish independence. Plugin approval additionally excludes both
the design author and current claimant. An unavailable reviewer escalates;
there is no self-review substitution.

`NEEDS_REVISION` follows the plugin-selected YAML `transitions` edge back to
the author work state. Its unchanged `execution.session_affinity` re-enters
the author session with that state's resolved model/options and revision-bound
feedback. Revised design content requires a fresh verdict; approval of an
earlier revision cannot authorize implementation. APPROVED lets implementation
continue the author affinity, never the reviewer's session. Review-driven
rewinds consume the same acquisition-wide revision allowance as other revisions.
Core interprets declared edges and opaque results; plugin policy owns these
domain approval and identity constraints.

### 4. Make native session evidence explicit

Use structured invocation input `resume_session` and adapter-observed session
metadata. Record adapter kind/version, configured engine, opaque native
ID/locator, portability scope, effective model and authenticated logical author.
Obtain native identity from structured engine output or a deliberately allocated
session file, not human-output scraping or “latest session.” An observed start
may be recorded as `in_flight`; only acknowledged completed visits permit
automatic dependent execution. Missing required identity yields
`SESSION_ID_UNAVAILABLE`. Preserve uncertain invocation evidence rather than
creating a fresh retry.

For codex, including `exec resume <id>`, explicitly re-pass the resolved model
with `-m` and supported configuration with `-c` on every turn, including effort,
under KB `fe5faec8`. Pi receives its per-state model and an explicit durable
session-file reference where session support is implemented. Unsupported resume
must be reported honestly. Engine equality is insufficient: adapter/session
format, account/provider scope, retained artifacts and supported model changes
must also permit resume.

Persist the observed descriptor and effective settings, or a non-secret digest
with recoverable settings, before dependent effects. Unexpected resumed identity
is a typed mismatch, not continuity. Native locators are private execution data
subject to scope and redaction; they neither authenticate the author nor confer
lease authority.

### 5. Persist run-owned state before F

Before F, before the run log exists, `RunState.affinity_sessions[<anchor>].session_id`
holds each affinity's engine session id in versioned, run-owned `run_states`
records in the source project's `.weft/daemon.db`, outside disposable workspaces.
F migrates these records into provenance-labelled log bootstrap/import facts;
thereafter affinity and stage state are log-derived views, as detailed below.
This is a proposed `RunStateStore`, not a claim that gate checkpoints already
provide it.

Record version, CAS revision, run/acquisition provenance, immutable scope,
optional opaque owner/task reference, workflow name/version/raw-definition
digest, logical author, predecessor run, `affinity_sessions`, `stage_visits`,
workspace/result references and continuation eligibility. `stage_visits` stores
outputs or digested artifact references by exact state and visit ordinal. Scope
binds authoritative project/store and repository identity; a filesystem path
alone is insufficient. Keep necessary continuation evidence without presenting
this snapshot as a full execution trace.

For declared continuity, require persistence of invocation intent before engine
execution, acknowledged session/output results before dependent effects, and
the final handoff before reporting range completion. Route these control writes
through the single reporting sink and authenticated lease guards. A persistence
failure yields typed `RUN_STATE_UNAVAILABLE` or `RUN_STATE_CONFLICT`, stops
dependent work and preserves evidence under existing finalization rules.
Uncertain execution stays uncertain. Do not globally change optional legacy
gate-checkpoint saving into a required operation.

Both placements need equivalent fenced storage access through the neutral port.
Validate current run/acquisition ownership at the mutation boundary; CAS and
caller-supplied identifiers alone cannot reject an expired lease. This work
does not move the pool queue or convert scheduling policy. Preserve one
finalizer, one terminal report and the existing required acknowledgment/loss
boundaries.

### 6. Preserve affinity across separate dispatch invocations

Affinity survives separate dispatch invocations of successive ranges of the
same task before the run log exists. The source-project `.weft/daemon.db`
records and required session/output artifacts survive between invocations.
For example, the stock software-engineering workflow may run
`needs_design..ready_for_implementation` now and its implementation range later.
These are stock state names, not aliases understood by core.

Each accepted later dispatch is a new run, audit session and acquisition under
ADR 0020. Admission selects the unique eligible predecessor under exclusive
task ownership, validates exact owner/task/scope/author/workflow digest and
result/workspace compatibility, and freezes `predecessor_run_id`. Import a copy
of affinity descriptors and necessary outputs with source run/visit provenance
into the new RunState before engine effects. Closed predecessor execution
content remains unchanged; handoff reservation/consumption is separately
serialized with exclusivity and CAS. Never import old authority, gate passes
or a cursor as permission to skip gates.

Only an acknowledged `range_completed` handoff is automatically eligible.
The scope/task index locates run-owned records; it is not a task-keyed session
authority. Reserve the handoff so competing successors cannot both consume it.
The current task must match the range entry through plugin mapping, and range
endpoints remain exact active-definition state names. A predecessor belonging
to a different task, owner, scope, author or definition refuses
`CONTINUITY_BINDING_MISMATCH` before engine effects. Multiple eligible candidates
refuse `CONTINUITY_AMBIGUOUS`; missing expected affinity refuses
`SESSION_AFFINITY_MISSING`. A new self-anchor with no expected prior context may
start fresh. Taskless runs do not discover predecessors through invented task
identity.

Retain closed run records and necessary artifacts beyond confirmed range
completion and gate-checkpoint clearance. The gate-checkpoint TTL does not
expire continuity. Retain through task lifecycle plus explicit retention policy,
or explicit operator retirement; retired continuity refuses later use instead
of silently replacing the author session. Cleanup requires durable retention of
needed evidence. A later range provisions a new managed workspace from the
validated predecessor result branch/head, with adapter portability checked;
do not reuse an old mutable checkout merely because a session refers to it.

If the recorded session can no longer be resumed, classify confirmed missing or
incompatible context separately from capacity, permission/transport failure and
uncertain started execution. Before E supplies transfer, escalate
`SESSION_RESUME_UNAVAILABLE`; an engine change within an affinity escalates
`SESSION_CONTEXT_TRANSFER_UNAVAILABLE`. Preserve context and result evidence;
do not silently start implementation in a new head. Operator recovery may
restore the session, repeat primer/review under the same author, or authorize
an audited handoff with approval satisfied separately.

The isolated reviewer receives the stored design and exact revision through
the plugin-owned artifact hooks. It does not transfer the author session.
Different engines without shared affinity are therefore usable before F;
changing engines within an affinity requires E's restoration capability.

### 7. Move authority into the F log

F imports each validated legacy snapshot once with its actual bindings,
affinities, stage/output references and explicit pre-F evidence boundary.
Migration must not invent historical tool events or gate passes. It uses
explicit migration authorization, never a terminal run's retired lease.
Unsupported versions, corrupt state or missing required artifacts refuse
continuation.

After verified import, atomically select log-backed authority and fence legacy
writes. `affinity_sessions` and `stage_visits` become reducer views; snapshots
carry workflow/reducer version and inclusive acknowledged log offset under
ADR 0021. Cross-run imports cite acknowledged source offsets and preserve task
binding checks. There is no permanent second session ledger or dual-write
authority. This is the sunset of ADR 0019 Amendment 1's temporary allowance,
not an implementation of F in Ad hoc orchestration.

### 8. Restore context from the log in E

`execution.context_transfer: run_log` permits a replacement native session on
engine change within an affinity or confirmed pre-execution resume failure.
`none` refuses transfer; reject unknown tokens. The default for declared
affinity is `run_log`. Before the capability exists, this policy produces the
typed unavailable escalation above, not an invented transcript from scattered
stage outputs.

E derives a versioned, bounded transfer manifest from acknowledged log facts
and verified artifacts: original goal/instructions, workflow/state/visit,
author, accepted outputs, current findings and revision/decision context,
result base/head and source run/offsets. Respect evidence levels: engine
assertions cannot become gate authority. Exclude credentials and fail when
mandatory evidence exceeds context budget or is unavailable; do not silently
truncate it. Record transfer intent/completion, new native descriptor and
lineage before further effects. An uncertain already-started invocation needs
reconciliation, not automatic transfer and duplicate execution.

### 9. Apply ordered capacity fallback in E

`execution.fallback_models` is an ordered list after the primary model. Each
entry has `model` and optional `options`, allowing a fallback effort override.
`execution.capacity_fallback` sets the thresholds:

```yaml
execution:
  fallback_models:
    - model: secondary-model
      options: {model_reasoning_effort: high}
  capacity_fallback:
    after_consecutive_failures: 2
    after_elapsed: 30m
```

With a nonempty list, two consecutive classified capacity refusals **or**
thirty minutes blocked selects the next entry, under KB `2f25c7f8`. Time starts
with the first capacity refusal in the blocked episode; successful invocation
clears that episode and consecutive count. Do not count gate rejection,
authentication/configuration errors, uncertain transport, local slot contention
or partial execution as provider capacity refusal. Waits respect cancellation,
execution timeout and renewal; authority loss permits no retry. Exhausting the
declared list escalates with a typed capacity reason.

Persist selected index/model, counters and episode in the log-derived view so
restart cannot reset thresholds. Keep the selected fallback across the same
logical task's continuation chain, including separate ranges; retry primary at
the next task boundary. Record switch reason and prior/next effective settings.
Never select an undeclared model or silently change engine/provider.

Prefer native resume on a compatible fallback model, re-passing all settings.
When that model cannot resume the session, `execution.context_transfer`
governs log-derived restoration into a new native session with unchanged
logical author. Disabled/unavailable transfer or insufficient evidence
escalates. Before E, executable fallback configuration is unsupported and must
be refused, not accepted and ignored.

### 10. Keep authorship independent of native portability

ADR 0001 requires the design author to defend and implement the design. Native
session continuity preserves that primer but does not authenticate its author,
approve its content or grant a handoff. E may restore the same logical author's
context in a replacement native session when identity and evidence remain valid.
A different author requires the audited handoff policy, with design approval
satisfied independently. Session loss and automatic summaries grant neither.
Session portability likewise cannot make self-attestation independent.

## Consequences

Per-stage settings and declared affinity allow effort changes and independent
review without losing the author's reasoning. They also introduce configuration,
lease/protocol and structured adapter-session contracts that must be adopted by
both placements and their consumers. Explicit unsupported settings fail closed;
absent fields preserve legacy behavior.

Durable before-F RunState storage, guarded mutation, retention and predecessor
import are prerequisites for the promised continuity. This cost exists regardless
of which implementation task carries storage work. The per-stage settings and
resume implementation needs the state contract; stage-range dispatch wires
eligible predecessor selection; the independent design-attestation reviewer stage
and plugin-owned artifact hooks consume the same execution schema. None may
claim chained continuity from an in-memory map alone.

The temporary record increases retained metadata/artifact obligations. Native
context may still be machine/account/workspace-local; a stored ID is no promise
of portability. Before E, losing required native context deliberately stops
continuation. F must provide an authorized migration and one authority after
cutover; E must prove evidence-complete transfer and classified capacity fallback.
No complete pre-F trace or automatic crash replay is promised.

Verification must observe argv, structured session metadata, reopened durable
records, actual gate calls and authority-store state. A three-state affinity
test with reviewer and revision re-entry must fail when mutated to resume the
previous stage. Chained-range tests must recreate invocation/store objects and
fail if persistence/import is removed. Also prove model/options survive lease
conversion, stale writers cannot mutate state, task mismatch refuses before
effects, resume failure escalates before E, and absent-field argv stays unchanged.
Later F/E proofs cover pure replay, single-authority cutover, transfer uncertainty
and the fallback OR thresholds. This ADR introduces no runtime implementation.

## Alternatives

- **Previous-stage or workflow-global session:** an intervening reviewer steals
  or contaminates the author's context. Declared affinity preserves the intended
  earlier session while keeping reviewer isolation explicit.
- **Arbitrary group-name affinities:** viable, but add separate initialization
  ownership vocabulary. Self-declared state anchors directly express the named
  earlier-stage requirement and refuse missing evidence.
- **Only gate checkpoints, memory or workspace files:** insufficient for the
  persistence and cleanup reasons in Context. A required run-owned record must
  outlive completed ranges and disposable workspaces.
- **Permanent task/session ledger:** creates a second execution authority and
  weakens run-keyed log migration. A task-scoped locator into run-owned records
  supplies discovery without owning session truth.
- **Keep one terminal run executing across ranges:** confuses context longevity
  with run/acquisition identity under ADR 0020. New runs import context and obtain
  fresh authority rather than reviving retired leases.
- **Fresh session whenever resume fails:** silently discards the primer and may
  repeat uncertain effects. Before E escalate; afterwards require explicit,
  evidence-complete restoration policy.
- **ProviderOptions or raw arguments as OPTIONS:** conflates dispatch and
  adapter controls and allows runner-owned session/workspace settings to be
  overridden through arbitrary flags. Use a validated execution-settings channel.
- **Freeze model/effort for a native session:** prevents phase-specific settings
  and conflicts with KB `fe5faec8`. Re-pass resolved settings on each invocation.
- **Implement F/E now:** violates KB `c291c274` sequencing. Temporary native
  continuity is bounded explicitly; log-derived transfer/fallback remain later.
- **Treat session identity as authorship or approval:** confuses context transport
  with authenticated principal and plugin policy, contrary to ADR 0001.

## Amendment — as built in the Ad hoc orchestration release (2026-10-22)

The operator ratified this record after its sections 1–6 and 10 shipped. Where the
implementation settled a question this record left open, or differs from its
examples, the shipped behaviour is:

- **Effort option.** The adapters read effort from the option key `effort` and map
  it to their own flag (codex passes it as `model_reasoning_effort`). The
  `model_reasoning_effort` key in the section 1 example is therefore illustrative,
  not the accepted key.
- **Placement.** Ad hoc honours per-stage settings. Pool does not yet honour them:
  it refuses with `EXECUTION_PLACEMENT_UNSUPPORTED` only when the start state, or a
  stage the run cannot avoid on its forward corridor, carries settings. Ambiguous
  paths are admitted and refused at stage entry, before that stage's engine runs.
  The same rule governs stages that declare artifacts. Lifting both refusals
  belongs to the unified-dispatch release.
- **Reviewer independence.** The independent stage runs under a restricted
  principal that the host issues and binds to the run's grant, its RunState
  admission and an observed fresh engine invocation; the engine cannot supply it.
  The principal is refused when it equals the design author or the claimant
  ([independent-design-stage.md](../architecture/independent-design-stage.md)).
- **Author continuation.** The stock workflow reaches implementation after review
  through runner-internal route states. Each declares the public status it
  projects onto, so route states never appear in the task-status vocabulary (see
  ADR 0015 on the separation of statuses and states).
- **Revision feedback.** Gate and artifact-hook findings, with severity, and human
  resume decisions reach the re-entered session as one delimited data block on
  every CLI engine path. Before this release the structured revision was written
  to the lease but never rendered into an engine prompt.
- **Terminal runs** close a stage visit still in flight as `aborted` before the
  terminal report, so no closed run's record shows a visit in progress.
- **Not yet built:** context transfer and capacity fallback (sections 8–9) and the
  run-log authority (section 7). An adapter with a fixed process deadline can still
  cut a long stage before the configured execution timeout; that defect is tracked
  separately.

## Amendment — pool placement as built in the Unified dispatch release (2026-10-25)

The placement bullet of the previous amendment described the interim rule. Pool now
honours per-stage settings, affinity and declared artifacts when its provider
attests support: the provider fences each RunState write inside the acquisition's
lease mutation and re-samples the lease clock after the RunState writer wait. A
provider without that support keeps the legacy contract, which refuses an
unavoidable declared stage as `EXECUTION_CONTRACT_UNSUPPORTED`; the placement
refusal remains only for placements with no staged runner
([stage-execution-settings.md](../architecture/stage-execution-settings.md#placement)).

## Amendment — named provider placement v1 (2026-12-04)

Under KB `4df03821` and KB `51df8bbd`, the named placement profile supports
permitted flat runs and non-session workflows without outputs or artifact
hooks. The profile supports stage engine, model, adapter-validated options,
and timeout with fenced run state. It refuses explicit ranges, session affinity,
independent session identity, log context transfer, capacity fallback, and
artifact outputs or hooks before effects. Design review session `91ee0a60`
approved this profile in [ADR 0020](0020-run-identity-and-dispatch-placement.md).

Named v1 refuses the shipped `software-engineering` workflow before effects
because its first work stage declares `session_affinity` and `outputs`
(`sdlc-contract/workflows/software-engineering.yaml:needs_design`). Artifact
hooks are a later extension. Pool and ad hoc retain their existing profiles.
