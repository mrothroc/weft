# ADR 0021 — Run event log and resume semantics: log-first; checkpoint = snapshot + offset

- **Status:** Accepted; operator ratification 2026-10-25, KB `be325a10`. The ruling emphasises the log-as-a-data-structure approach: the per-run append-only, totally ordered event stream is the source of truth, and every other state (workflow cursor, statuses, gate results, snapshot-plus-offset checkpoints, session context, audit and training views) is a view derived from it or a consumer of it. No message broker is implied; the durable store is the simplest append-only store that meets this record's contract.
  Amended 2026-12-04 (KB `d84d0e5e`): fleet result-ref push exception.
  Amended 2026-12-07 (Accepted, operator ratified 2026-12-07, KB `b3437363`): coordinator consumption of terminal delivery.
- **Date:** 2026-10-12
- **Decider:** proposed by the single-shot workflow run release's run-log lane; binding operator decisions KB `361d704c` and KB `206e9033`
- **Related:** [ADR 0012](0012-runner-runtime-unavailable-policy.md) (audit and
  finalization), [ADR 0019](0019-execution-model-and-placement.md) (execution model),
  [ADR 0020](0020-run-identity-and-dispatch-placement.md) (confirmed identity
  and placement contract),
  [daemon stdio protocol](../architecture/daemon-stdio-protocol.md)

## Context

KB `5c77b149` further requires a dispatched persistent-project or single-shot
workspace-result outcome to name its retained local branch, head commit and base.
The run does not push; merge/pull-request integration stays with the
coordinator/operator. A Complete with no reachable validated result reference
cannot be confirmed, and the executor never runs in a partially provisioned
workspace. This record fixes the terminal event's neutral carrier; the trust-fix
execution/workspace result owner enforces reachability refusal.

Current provisioning/cleanup anchors clarify the delivery boundary:
`core/executor/workspace_worktree_managed.go:managedWorktreeProvisioner.Provision`
pins the source HEAD before allocation and records the branch
`weft/lease/<workspace-id>` and base in
`core/executor/workspace_worktree_record.go:WorktreeRecord`.
`core/executor/workspace_worktree_managed.go:managedWorktreeProvisioner.Cleanup`
and `core/executor/workspace_worktree_managed.go:managedWorktreeProvisioner.cleanup`
use `core/executor/workspace_worktree.go:cleanupWorktreeLocked` for checked tree
removal; `core/executor/workspace_worktree_managed.go:finalizeManagedRecord`
removes workspace bookkeeping. These paths retain branch refs; the result must
be named in delivery, not described as a branch deleted by current cleanup.
`core/worker/workflow.go:WorkflowRunner.runWorkflow` and
`core/executor/runtime.go:RunnerRuntime.Run` handle a provisioning error before
engine execution, including a returned partial workspace.

Operator decision KB `361d704c` makes an append-only run event log the source of
execution truth: checkpoint = snapshot + log offset; workflow cursor and
engine-session context are derived views. KB `206e9033` permits a versioned open
envelope and distinguishes host-observed, engine-reported and runtime-attested
evidence. The log is keyed by run; task correlation is optional. Required fields
must contain no SDLC task, release, design or acceptance-criteria concept.

[ADR 0019](0019-execution-model-and-placement.md) governs one plugin workflow
across placements. KB `3893b841` pulls the single-shot workflow seam forward;
that release supplies one reporting interface and an adapter to existing
reporters. Durable run-log storage, replay-based resume and per-stage
engine/session continuity remain later implementation. This record decides their
semantics without claiming that they ship in the single-shot release.

Current code imposes the following preservation constraints:

- `core/executor/checkpoint.go:GateCheckpoint` stores gate progress, serialized
  stage output, workspace path/URI, engine/model, retry metadata, acquisition
  identity and creation/expiry. It has no workflow cursor, engine-session context,
  log offset or pending terminal report kind/payload.
  `core/executor/checkpoint.go:CheckpointStore` replaces a snapshot by TaskID;
  this is not a run journal.
- `core/executor/runtime_checkpoint.go:RunnerRuntime.saveCheckpoint` and
  `core/worker/workflow_checkpoint.go:WorkflowRunner.saveWorkflowCheckpoint`
  are best-effort. They use
  `core/executor/checkpoint_shared.go:SaveWorkspaceCheckpointMetered`;
  `core/executor/checkpoint_shared.go:BuildGateCheckpoint` constructs the saved
  evidence and TTL. `core/worker/loop_resume.go:WorkerLoop.processCheckpoint`
  renews the saved acquisition, and
  `core/worker/loop_resume.go:WorkerLoop.resumeGateEvaluation` evaluates remaining
  gates without invoking the engine. It does not continue remaining workflow
  stages. Legacy RetryCount is not validated acquisition-wide revision usage.
- `core/worker/loop_lease_loss.go:WorkerLoop.captureExecution` captures the binding;
  `core/worker/loop_lease_loss.go:WorkerLoop.runTask` bootstraps renewal and uses
  `core/worker/loop_lease_loss.go:WorkerLoop.executionLoop` to wrap execution and
  reporting before `core/worker/loop.go:WorkerLoop.runTaskBody`.
  Current outcome arbitration belongs to
  `core/executor/run_finalizer.go:RunFinalizer`,
  `core/executor/run_finalizer_outcome.go:TerminalOutcomeLatch` and
  `core/executor/run_finalizer_outcome.go:ResolveRunOutcome`.
  `core/executor/confirmed_outcome.go:ConfirmedOutcomePrecedesLoss` is retained
  but has no production callers; it is not the arbitration seam.
- `core/executor/gate_evaluation.go:PersistGateEvaluation` requires audit
  acknowledgment before dependent action.
  `core/worker/workflow_retry.go:WorkflowRunner.recordWorkflowGateEvaluation`
  records an actual bound gate/edge, whereas
  `core/executor/runtime_gate_evaluation.go:RunnerRuntime.recordGateVerdict`
  records one truthful aggregate for a nonempty flat roster and no fabricated
  verdict for an empty roster. ADR 0012's audit, aggregate-verdict, finalization
  and revision amendments preserve these distinctions.
- `plugins/weft-local/internal/storage/sqlite/queue.go:SQLiteTaskLeaser.LeaseTask`
  advances generation using
  `plugins/weft-local/internal/storage/sqlite/queue_generation.go:leaseGenerationAdvance`.
  Queue row identity is distinct from TaskID; token alone is not an acquisition
  fence. `core/executor/lease.go:LeaseRef` carries token plus opaque generation.
  `plugins/weft-local/internal/storage/sqlite/queue_authority.go:leaseAuthorityPredicate`
  checks exact generation, active status, expiry, owner and scope inside
  `plugins/weft-local/internal/storage/sqlite/queue_mutation.go:SQLiteTaskLeaser.WithLeaseMutation`.
  `core/worker/loop.go:WorkerLoop.heartbeatLoop` triggers live-lease renewal;
  `plugins/weft-local/internal/storage/sqlite/queue_renewal.go:SQLiteTaskLeaser.RenewLease`
  reanchors finite expiry without advancing generation.

Existing patterns were checked before specifying the log:
`core/executor/audit.go:AuditTrail.Record` appends in memory;
`internal/quest/store.go:Store.AppendJournalEntry` is an immutable journal in a
separate bounded context;
`plugins/weft-local/internal/storage/sqlite/task_progress.go:createTaskProgress`
appends plugin audit rows;
`plugins/weft-local/internal/storage/sqlite/design_attestations.go:txStore.CreateDesignAttestation`
uses sequenced audit evidence;
`internal/plugin/initdiag/progress.go:Trace.emit` serializes a versioned sequence
but intentionally ignores diagnostic write failures;
`plugins/weft-local/handlers_interchange_import.go:interchangeEnvelopeDigest`
uses canonical content for retry identity; and
`plugins/weft-local/internal/storage/sqlite/escalation_outbox.go:txStore.insertPendingEscalation`
with `plugins/weft-local/internal/storage/sqlite/escalation_outbox.go:SQLiteStore.DeliverPendingEscalation`
separates committed intent from external consumption. These provide principles,
not a complete run-keyed, sequence-idempotent, lease-fenced durable store. Do not
reuse their domain tables as the run log.

The [daemon stdio protocol's workspace contract on escalation](../architecture/daemon-stdio-protocol.md#workspace-contract-on-escalation)
requires redispatch to re-earn rejecting gates and use a **fresh audit session**.
`internal/mcp/daemon_redispatch.go:DaemonTool.handleRedispatch` delegates to
`internal/daemon/dispatch/redispatch.go:Service.PrepareRedispatch`, which opens a
fresh work session when that capability is wired;
`internal/daemon/dispatch/redispatch.go:Service.buildRedispatchWorkflowSpec` asks
the plugin for start state, and
`internal/daemon/dispatch/redispatch.go:Service.submitRedispatch` submits the new
execution. Redispatch is not replay of a committed event prefix. ADR 0015 owns
plugin status-to-state mapping; ADR 0009 owns active workflow resolution.

KB `b35f6e7b`, `aba951ca`, `cf516e97` and `fd12fc07` already decide the failure
policy: refused/unavailable state or progress acknowledgment stops workflow work
and selects the sole ordinary Fail; terminal refusal cannot become success or
permit a secondary report. Refused and unavailable remain distinct. The sink
must preserve these rulings, not create an alternative failure policy.

## Decision

### Dependencies on ADR 0020 — run identity and dispatch placement

[ADR 0020](0020-run-identity-and-dispatch-placement.md), especially its
“Contract with D_ADR2” section, confirms the identity and placement contract
consumed here. This record makes no independent identity-minting decision.

1. Dispatch admission mints an opaque run identifier once after request validation and before first submission/acquisition; replays of the admission key reuse it. Task identity is optional and distinct. Taskless runs never fabricate a task identifier.
2. `attempt` is the one-based acquisition epoch allocated by acquisition authority when it binds an authenticated grant. The first grant is attempt 1; refusal before any grant consumes none. Under operator KB `8e7f3479`, intentional redispatch creates a new run with a fresh audit session and first grant attempt 1. Submission retries retain that new run. The EventSink consumes the resolved run/attempt and never derives either from TaskID, ExecutionID, gate attempts, RetryCount or lease_generation.
3. Renewal and reconnection under the same still-live grant retain acquisition, attempt and stream. Every new acquisition of a continuing run, including a changed lease_generation, advances attempt and requires a new authenticated writer binding; the prior binding is fenced.
4. Sequence is run-wide and never resets at an attempt boundary. Redispatch's new run has its own stream. A replay continuation cannot silently switch identity. `core/executor/run_binding.go:RunBinding.PredecessorRunID` is optional run-level metadata naming an authoritative predecessor when known; absence never permits fabricating a predecessor from task identity.
5. ADR 0020 supplies equivalent lease/heartbeat/loss authority for ad hoc and queued placement and an admission-supplied run-to-acquisition binding that the sink validates against captured authority. Queue membership and task existence are not prerequisites for the event contract.
6. Dispatch supplies immutable placement and first-submission `DispatchedAt` facts, preserved across retries. The seam records its own start once per invocation, after usable provisioning and before the first engine or gate effect, with `start_scope=invocation`. Dispatch-to-start latency uses that dispatch time and this invocation's start; refusal before start has no start value and never substitutes dispatch time. Each later acquisition records its own invocation start without claiming it is the original. Cross-attempt preservation of original run-start is resume, implemented later. Optional `attempt_start` is a best-effort observation and does not establish cross-attempt continuity. This ADR does not define dispatch routing, scheduler transfer/dedup or retirement of daemon run.
7. A true absence of workflow runs RunnerRuntime inside the same guarded seam, with the same lease, renewal, loss, finalizer, sink, workspace and result branch, evaluating actual GateNames and disclosing no-workflow under KB `2d737ecc`. Named invalid, declined or missing-method workflows refuse without downgrading; an empty roster evaluates nothing and says so.


### Release boundary

**NORMATIVE FOR THE SINGLE-SHOT RELEASE:** the neutral versioned open envelope, a single run reporting sink, captured run/attempt/generation on every emitted event, ordered delivery, stable retry identity, required-versus-best-effort failure behavior, mapping to existing reporters, truthful acknowledgment/confirmation semantics, and the validated terminal result-reference carrier under KB `5c77b149`. The existing-reporters adapter must not present itself as a durable run-log implementation.

**DECIDED, IMPLEMENTED LATER:** the durable append store, authoritative log-derived views, snapshot-plus-offset checkpoints, pure replay, continuation of remaining stages, engine-session context recovery and crash recovery across acquisitions. These are decisions, not an implementation plan for later releases. This record adds no store, cursor table, session table, migration, resume command or engine extension.

### Version 1 open event envelope — normative now

Every event carries the fields below. Names are the contract for the seam; Go API signature details belong to its separate reviewed design.

| Field | Meaning |
| --- | --- |
| `schema_version` | Positive envelope version; first contract is 1. |
| `run_id` | Required opaque run identity supplied under ADR 0020. |
| `attempt` | Required identity/ordinal supplied under ADR 0020; not a gate attempt or revision count. Its representation must match that ADR. |
| `event_id` | Required opaque identity of this immutable event, stable for exact retries. |
| `producer` | Required originating producer identity/role; the host ingress is accountable for attribution. |
| `sequence` | Positive monotonically ordered position in this run, across its attempts if any. One run sequencer orders all producers. |
| `lease_generation` | Required opaque captured generation for the acquisition emitting the event; no host arithmetic or inference. |
| `kind` | Required open event name, with producer-specific names permitted. |
| `stage` | Required field; opaque workflow stage/state when applicable, explicit null for run-wide events. A visit/revision ordinal in the payload disambiguates repeated stage visits. |
| `timestamp` | Required producer observation time in UTC. Sequence establishes order; timestamps do not confer authority or order competing clocks. Compared SQLite timestamps use `core/timefmt.Format`. |
| `evidence_level` | `host-observed`, `engine-reported` or `runtime-attested`, assigned/validated at trusted ingress. |
| `durability` | `required` or `best-effort`; core contract fixes its minimum for core event kinds. Producers cannot downgrade authorization/audit/terminal facts. |
| `payload` / `artifact_ref` | At least one non-null payload or artifact reference. Both may be present. Payload retains arbitrary JSON; a reference describes immutable content with media/schema information and digest where content is used for recovery. Terminal payloads additionally carry the neutral `result_reference` contract below; an outer artifact reference does not replace it. |

Additional fields and payload keys are allowed and must survive export/round-trip. Open means extensible data, not permissive authority. Missing required fields, unsupported envelope versions or invalid core control payloads cannot authorize execution. Unknown names remain readable/exportable; a future reducer skips unknown best-effort telemetry but refuses execution continuation through an unknown required event. Unknown evidence levels are preserved for inspection and cannot satisfy a trusted control predicate. Core emits only the three supported levels.

Host observation establishes only what the host saw (for example, a received gate acknowledgment or process exit). Engine reports establish that an engine asserted a fact, never that the host's bound gate passed. Runtime-attested events require an authenticated controlled-runtime attestation whose provenance can be verified; setting the string alone grants nothing. This release can emit host-observed evidence for arbitrary engines; it does not implement runtime attestation. Do not infer missing tool-level traces or session continuity from a host-level event.

The bearer lease token and task-scoped credentials are not public envelope fields. The sink uses a private authenticated lease binding/context to check authority. Optional opaque plugin metadata may carry task correlation; task identity is not required and does not key the log. Producer names identify roles/adapters, without paid-product vocabulary.

### Terminal payload result reference — normative now

KB `5c77b149` requires the outcome of a dispatched `persistent_project` or single-shot workspace-result run to name its delivery. Every terminal-outcome payload carries `result_reference`: a neutral result descriptor, independent of task, release, review or integration vocabulary. For the named local Git-branch delivery its fields are:

| Payload field | Contract |
| --- | --- |
| `result_reference.kind` | `git_branch`, identifying the result representation. Other result kinds must have their own validated neutral reference contract; this record introduces no other delivery mechanism. |
| `result_reference.ref_name` | The retained local result branch name; a worktree path or unattached object ID alone is insufficient delivery. |
| `result_reference.head_commit` | The commit resolved from that named result branch at terminal validation, frozen with the terminal payload. |
| `result_reference.base_commit` | The recorded run starting/base commit, so the result is interpreted relative to its base. It is not inferred from a later moving checkout HEAD. |

The descriptor is in the terminal event's payload even when the outer event also contains an artifact reference. Preserve it unchanged in the selected outcome and its acknowledgment/confirmed fact so future log-derived views can identify the delivered result. Event producers must not replace it with SDLC metadata. The reference is host-observed only after the execution/workspace authority has validated it; an engine assertion alone is not a reachability check.

`result_reference` may be null only when the run produces **no workspace result**, with that absence stated explicitly in the terminal payload as `result_absence_reason: no_workspace_result`. A non-workspace observational run or a provisioning failure before a usable result exists can describe this absence; a dispatched persistent-project/single-shot workspace-result Complete cannot waive its delivery requirement by declaring absence. For a workspace result, failure/escalation payloads retain its reference, with failure diagnosis distinguishing an unvalidated/unreachable candidate from validated delivery. They cannot assert successful reachability or misclassify a workspace result as no_workspace_result merely because validation failed. This descriptor does not impose a new “head differs from base” rule or certify that bound gates passed.

The **trust-fix task's execution/workspace result owner validates reachability**, under the run's existing lease guards before confirming completion: the named branch resolves to the reported head in the run's repository, its recorded base is available for the relative result, and cleanup will retain the named branch as delivery. That task enforces refusal and the no-partial-execution rule. This ADR specifies the log carrier and invariant: a Complete for a workspace-result run without a reachable validated result reference is not a valid confirmed completion, and no sink/reducer may present it as one. It adds no alternative terminal sequence, validation-failure reason code or implementation of the validator. Preserve the existing single finalizer and typed refusal policy.

The result branch survives worktree cleanup and remains the named local delivery; the run never pushes it to a remote. Integration by merge or pull request stays with the coordinator/operator. Retaining delivery does not require keeping a successfully cleared worktree directory: cleanup can remove that directory only under existing retention/authority rules and without deleting or orphaning the result branch. On unconfirmed terminal delivery keep checkpoint/workspace as already required; branch retention grants no new cleanup authority. Provision returning any error, including a non-null partial workspace with an error, cannot admit engine execution. Log failure or absence honestly instead of inventing a valid result. These are KB `5c77b149`'s constraints, not a new placement choice.

**Amendment (2026-12-04, KB `d84d0e5e`).** For a self-hosted fleet run, the
retained delivery is the verified create-only ref
`refs/heads/weft/results/<run>/attempt-<N>-g<G>` on the configured result
remote, with the same branch/head/base terminal facts. That one push is the only
exception to "never pushes it to a remote" above and to "without remote push" in
§ Consequences. Integration, branch disposal, retention authority and the
event-stream and resume decisions are unchanged. Local and ad hoc runs remain
no-push. See [ADR 0025](0025-self-hosted-worker-fleet.md) § 4.

**Amendment (2026-12-07). Status: Accepted (operator ratified 2026-12-07, KB `b3437363`).**
The coordinator or operator may invoke Weft's explicit land step as a
consumer of confirmed terminal delivery. Its target write is an integration
effect under coordinator authority. A run never integrates, and local and
ad hoc runs never push. The accepted fleet exception permits only delivery
of the attempt-named, create-only result ref. Land receipts describe later
integration and leave the original terminal event and run stream intact.
Resuming a land queue uses its integration receipts under fresh coordinator
invocation, separately from run recovery and replay. See
[ADR 0020](0020-run-identity-and-dispatch-placement.md#coordinator-landing)
and [Result landing](../architecture/result-landing.md).

### One sink and reporter mapping — normative now

EventSink and envelope types belong in the leaf `core/executor` context alongside `TaskSource`, with no import of `core/worker`. The single-shot seam in `core/worker` owns workflow interpretation and guards; the adapter bridges sink delivery to current reporters without constructing another terminal owner. All run reporting passes through that one sink instance, including finalizer-originated reporting and checkpoint operations. Polling registration and authority renewal remain lease-control capabilities rather than being executed by trace replay; their observations can also be emitted without replacing the authority mechanism.

| Event kind / operation | Delivery class and reason | Existing adapter boundary |
| --- | --- | --- |
| `lease_ack` (when the selected runner calls it) | **Durability-required**: admission acknowledgment must precede dependent work. Failed admission selects the sole ordinary Fail while authority permits it. | `core/executor/runtime.go:TaskSource.AckTask`, `core/executor/runtime.go:RunnerRuntime.Run` |
| `state_ack` / workflow entry | **Durability-required**: a traversed edge cannot advance in memory past a refused/unknown write (KB `fd12fc07`). State names remain opaque and actual `from`/`state` are required. | `core/executor/workflow_state.go:ReportWorkflowState`; before progress, engine or gates |
| `progress` (synchronous reporter) | **Durability-required**: both refused and unavailable writes stop work and select one Fail; never log-and-continue or read-back reconcile (KB `b35f6e7b`, `aba951ca`). Progress remains status-neutral. | `core/executor/progress_report.go:ReportProgress`, `core/executor/progress_report.go:NormalizeProgressReportError` |
| `gate_evaluation` / `gate_verdict` | **Durability-required**: every actually evaluated passed/rejected/unavailable/error outcome is acknowledged before checkpoint, advance, retry or disposition (ADR 0012, KB `fd12fc07`). | `core/executor/gate_evaluation.go:PersistGateEvaluation`; preserve per-bound-gate or truthful aggregate attribution |
| `audit` (control or disposition evidence) | **Durability-required**: required authorization/disposition evidence cannot be lost while allowing its dependent action. The gate audit is this same required evaluation operation, not a second fabricated evaluation. | `core/worker/workflow_unavailable.go:WorkflowRunner.recordEvaluation`, `core/executor/gate_evaluation.go:PersistGateEvaluation` |
| `terminal_outcome` and delivery receipt | **Durability-required**: selection is not confirmation, and refusal cannot become success or authorize another report (KB `cf516e97`, `fd12fc07`). Payload carries its result reference or explicit no-workspace-result absence; a workspace-result Complete requires a validated reachable retained reference (KB `5c77b149`). | `core/executor/run_finalizer.go:RunFinalizer.deliver`; one existing owner selects/prepares/delivers C/F/E |
| `checkpoint_save` and optional snapshot dehydration | **Best-effort** today: optional recovery optimization; failure leaves recovery pending and does not invalidate acknowledged work. | `core/executor/checkpoint_shared.go:SaveWorkspaceCheckpointMetered`, `core/executor/checkpoint_shared.go:SaveCheckpointMetered`; `core/worker/workflow_checkpoint.go:WorkflowRunner.saveWorkflowCheckpoint` |
| `checkpoint_clear` (when a store exists) | **Durability-required for clearance/cleanup authorization**: a failed delete does not acknowledge clearance. Keep workspace and checkpoint; do not replace a previously confirmed terminal outcome or send another report. | `core/executor/run_finalizer.go:RunFinalizer.retain`, `core/executor/checkpoint_shared.go:DeleteCheckpointMetered` |
| Output-tail / diagnostic telemetry | **Best-effort**: optional trace observation, no gate, state or success authorization. | `core/executor/runtime_output.go:StartOutputFlushLoop`, `core/executor/runtime_output.go:OutputReporter` |
| Engine/stage start/end observations with no present control dependency | **Best-effort now**: they do not supply a replay-resume guarantee. Later resume-critical stage facts become required. | Host-observed events through the sink; missing engine tool traces remain incomplete evidence |
| Placement, dispatch-to-start latency, optional `attempt_start`, informational metrics | **Best-effort**: useful observations that do not determine whether workflow work is authorized or passed. | Neutral sink telemetry; never fabricate missing timing or report that failed telemetry was persisted |

Checkpoint save and checkpoint clearance are deliberately separate kinds. A failed best-effort save may continue, while a failed clearance prevents cleanup. Optional telemetry about a completed retention operation is best-effort and cannot substitute for its required acknowledgment. Required workspace cleanup-ready/disposition checks retain their existing retention barrier; recovery-hold observations do not authorize work or deletion.

A request is distinguishable from the accepted fact in its payload or a separate kind: entering a state or selecting Complete does not prove acknowledgment. A terminal sink receipt cannot be confused with an engine-emitted success assertion. Nil from the adapter to current reporters means its named reporter operation was acknowledged with the existing guarantee; it does not mean a new journal committed the full envelope. The later durable sink meets the append contract below. An adapter cannot silently promote a refused/unavailable reporter result into append success.

#### Required-event failure rule — normative now, settled by the KB

A required event is delivered synchronously at its existing effect boundary. No dependent workflow action is admitted before usable acknowledgment. A sink append/delivery error, explicit refusal, missing required capability or uncertain acknowledgment is a typed non-success result preserving the underlying event and error class. This rule applies by **event kind**, regardless of which adapter layer encountered the failure; there is no special “legacy result” escape from the policy.

**“No further effects” means no further workflow effects:** no engine/stage execution, gate evaluation or retry, state traversal/entry, ordinary progress, new gate/control audit, positive disposition, or success report after a required acknowledgment fails. It does not prohibit the sole terminal failure mandated below, cancellation/join/retirement, bounded evidence-preservation bookkeeping, or permitted post-confirmation retention. It cannot roll back a write that committed without a usable acknowledgment.

| Failed required delivery | Permitted afterwards | Prohibited afterwards / typed result |
| --- | --- | --- |
| State entry or synchronous progress: explicit refusal | Stop ordinary work; attempt **exactly one ordinary Fail**, itself a required terminal event, through the same RunFinalizer. Preserve `ProgressReportError` with `refused`. Worker continues polling. | No later stage, gate, retry, state entry, ordinary progress, success or extra report. KB `b35f6e7b`, `fd12fc07`; `core/executor/run_finalizer.go:RunFinalizer.FinishRun`. |
| State entry or synchronous progress: unavailable/missing/malformed acknowledgment | The same sole Fail and stop policy; preserve `ProgressReportError` with `unavailable` distinctly from refused. A transient store failure ends this run. | No log-and-continue, read-back reconcile or automatic resend of the uncertain entry/progress. KB `aba951ca`, `fd12fc07`; `core/executor/progress_report.go:NormalizeProgressReportError`. |
| Lease acknowledgment | Stop admission; select one ordinary Fail through the existing finalizer while authority permits; keep original admission cause/reason. | No engine/provisioning work dependent on the failed acknowledgment; no synthetic success. Existing behavior at `core/executor/runtime.go:RunnerRuntime.Run`, consistent with KB `fd12fc07`. |
| Gate verdict/evaluation or required control audit: missing/refused/uncertain delivery | Return `GateEvaluationRecoveryError`; keep last acknowledged state/claim, available workspace and any valid checkpoint; permitted preservation effects only. | **Zero terminal reports**, no advance/checkpoint save/retry/re-evaluation; do not convert to generic fallback Fail. ADR 0012; KB `fd12fc07`; `core/executor/gate_evaluation.go:PersistGateEvaluation`. |
| Terminal outcome, including the sole Fail after state/progress failure: preparation denied or report refused/uncertain | Return existing terminal/preparation non-success classification; after attempted unconfirmed submission preserve `TerminalReportError` and its causes. Hold available workspace and valid checkpoint; log/count refusal; default polling continues. | No success log, same-run retry, secondary Fail/Escalate, checkpoint deletion or physical workspace cleanup. KB `cf516e97`; `core/executor/run_finalizer.go:RunFinalizer.deliver`, `core/executor/run_finalizer.go:RunFinalizer.Stop`; `core/worker/terminal_report.go:WorkerLoop.observeTerminalReport`. |
| Checkpoint clearance after a confirmed C/F/E | Retain workspace, keep uncleared checkpoint and disclose failed clearance; preserve the already confirmed terminal result/receipt. | No physical cleanup or second report; a telemetry event cannot certify clearance. `core/executor/run_finalizer.go:RunFinalizer.retain`; KB `cf516e97`/`fd12fc07` confirmation and honesty boundaries. |

“Exactly one Fail” means one selected/submitted operation in the running finalizer, not an unlimited retry. Genuine lease loss, expired authority, cancellation before authorized preparation, or denied terminal admission never grants permission to report: those existing guards may prevent submission. If the Fail is accepted, `HandledRunError` joined with the distinct `ProgressReportError` describes accepted failure; checkpoint clearance and normal failure cleanup may follow through the existing finalizer. If the Fail is refused/uncertain, `TerminalReportError` wraps its underlying causes, checkpoint/workspace remain held, and no successor report occurs (KB `b35f6e7b`, `aba951ca`, `cf516e97`). Final frozen notification failure may select only its prepared, still-unsubmitted Fail alternative; it cannot replace an already submitted outcome (`core/executor/run_finalizer.go:RunFinalizer.SelectNotificationFailure`).

An **acknowledged rejected gate verdict** is not a refused sink write. Likewise, an acknowledged unavailable/error evaluation is its truthful audit outcome, not a missing audit. After successful audit acknowledgment, the existing retry/unavailable policy applies using ADR 0012's shared classifier/resolver and actual binding. A sink error must never fabricate a pass or an unavailable-policy waiver.

#### Permitted preservation effects and authority

`core/executor/run_finalizer.go:RunFinalizer.Stop`/`core/executor/run_finalizer.go:RunFinalizer.hold` and `core/executor/workspace_disposition.go:WorkspaceRecoveryState.Hold` may mark recovery unsettled and retain material after a failed required delivery. This is preservation, not a workflow state transition, new verdict, cleanup-ready certificate or terminal outcome. It strengthens evidence retention required by KB `cf516e97` and ADR 0012. Its own failure is disclosed with the original typed cause; it does not trigger another terminal report, repeated audit or recursive failure emission. An absent optional disposition recorder manufactures no acknowledgment.

The existing deferred unlock in `core/worker/loop.go:WorkerLoop.runTaskBody` is permitted bounded acquisition-lock housekeeping, not workflow continuation. It preserves the checkpoint and workspace and never authorizes completion. It is skipped on lease loss and goes through the provider's existing acquisition checks (`core/worker/lease_guard_storage.go:guardedTaskLocker.UnlockTask`, `plugins/weft-local/pluginserver/bridge_daemon_mutation.go:daemonWorkerBackend.mutateExecution`). A refused/unconfirmed unlock logs the failure; it cannot clear a successor's lock or grant work/reporting authority. The permit to perform housekeeping is not a permit to delete recovery material.

Stop/cancel and join admitted work, release local resources and return the typed failure to the caller. All run reporting, including preservation observations and permitted failure/retention operations, still uses the single sink; permitting preservation is not permission to bypass it. The sink and lease wrappers preserve optional-interface absence and bounded finalizer contexts. On actual ownership loss no loser writes, reports, deletes or cleans; late loss after a confirmed outcome remains diagnostic under `core/executor/run_finalizer_outcome.go:TerminalOutcomeLatch` and `core/executor/run_finalizer_outcome.go:ResolveRunOutcome`. The retained `core/executor/confirmed_outcome.go:ConfirmedOutcomePrecedesLoss` helper is not production arbitration.

Under KB `cf516e97`, `core/worker/terminal_report.go:WorkerLoop.observeTerminalReport` logs refused terminal delivery at ERROR and increments its refusal counter; `core/worker/loop.go:WorkerLoop.Run` keeps polling by default. `core/worker/terminal_report.go:TerminalReportRefusedHook` may observe the typed refusal and choose to stop the loop; it gains no reporter, lease/store capability or checkpoint-deletion authority. A standalone single-shot caller receives the non-success typed run result. `core/worker/loop_resume.go:WorkerLoop.processCheckpoint` permits later-boot saved-token terminal retry within checkpoint TTL; this remains the separately authorized gate-only recovery boundary, not a same-run sink retry or log replay.

#### Best-effort failures and truthful observability

On best-effort output, optional snapshot-save or telemetry sink error, log redacted event identity/cause and continue while the lease remains valid. The sink returns an error rather than a successful persistence acknowledgment; consumers must not label that observation delivered or the trace complete. These observations do not answer whether a bound gate passed or a lifecycle write succeeded, so KB `fd12fc07` does not turn missing placement/latency telemetry into workflow failure. The actual run outcome still comes from required acknowledgments and finalizer confirmation. A missing optional trace cannot waive any required check. Checkpoint-save failure retains recovery-pending semantics; checkpoint-clearance failure remains the separate required cleanup barrier.

Required-event failures are surfaced through typed non-success run results and the existing refusal counter/hook behavior, never only a headless warning. Best-effort errors are logged under the seam contract; they make no positive persistence/trace-completeness claim. Local diagnostics must not recursively emit a failure through the same failed sink. A later best-effort error cannot replace an already confirmed terminal outcome; actual lease loss still prohibits ordinary writes independent of event durability.

### Idempotent append and append authority

The interface must freeze event contents before delivery, serialize a run's event order, and retain `(run_id, sequence, event_id)` on an exact retry. Sink contract: append keyed by `(run_id, sequence)`; an identical immutable event at that key returns its original acknowledgment without adding a row or reapplying a reporter effect. Different contents or event identity at an occupied key return a typed conflict. Never replace a committed row. Equality includes open extension data and artifact identity, not just known fields. Canonical semantic JSON equality avoids treating whitespace/key order as a new event; the concrete canonical representation is a store concern, not a claim that the existing import canonicalizer handles arbitrary run payloads.

This release carries the key and enforces single-invocation ordering; its adapter delegates existing operation idempotency and cannot promise crash-wide exactly-once or durable `(run, sequence)` deduplication. An in-memory duplicate receipt can suppress a same-invocation duplicate, but loses that protection on restart. The later store must implement the durable unique key, conflict rule and original receipt. A durable ACK means the record survives the sink's documented crash boundary; queueing in RAM, fire-and-forget I/O and uncertain transport success are not durable ACKs.

Every new append must validate the authenticated run/attempt-to-acquisition binding, exact captured generation, owner, scope and nonexpired active authority in the same serialization/transaction boundary as the append. Run identity, event identity, sequence and producer strings are not authority. A stale writer cannot append even to an unused sequence slot. A retry by a stale writer may at most obtain a read-only already-committed receipt under read authorization; it gains no new append or effect permission. Keep bearer references private. Ad hoc authority uses ADR 0020's equivalent provider mechanism; do not make task_queue an architectural dependency of the neutral log.

Renewal keeps the same generation; reacquisition advances provider authority. The run sequencer must serialize multiple producer streams, rather than letting each producer restart sequence numbering. Sequence never resets within one run. A best-effort failed emission may leave a gap; gaps are not evidence of a completed stage. Only acknowledged control facts reconstruct state. Future resume obtains the durable tail and fenced sequencing authority before allocating more positions; it never resets to zero or assumes a local failed append was absent.

Terminal finalization is special: log intent must be durably acknowledged before the terminal provider mutation; its confirmed fact must be recorded with that mutation or supported by an authenticated receipt for that exact finalization. This is not a new ordinary append permission after terminalization. The local pattern at `plugins/weft-local/internal/storage/sqlite/queue_mutation.go:SQLiteTaskLeaser.WithLeaseMutation` distinguishes exact terminal receipt access from active authority. If the log and reporter cannot commit together, intent alone is pending/uncertain and must be reconciled from authoritative acknowledgment; it cannot be projected as confirmed Complete. This ADR does not promise global atomicity between arbitrary external systems, durable provider idempotency, or exactly-once execution.

### Log-first recovery — decided, implemented later

The authoritative run trace contains control facts needed to reconstruct the workflow: recorded workflow identity/version or immutable definition reference, actual state traversals, admitted engine invocations and their outcomes/artifacts, gate outcomes/policies, revision allowance and usage, session/context references when the engine supports them, and selected/delivered terminal outcome facts. All use the open envelope. With the later durable log, effect admission intent is acknowledged before the effect is invoked, and resume-critical stage outcome/control facts are acknowledged before dependent stage effects. A crash between intent and completion remains uncertain, not permission to repeat. This does not require every opaque engine tool call to be observable. Plugins project their lifecycle views; core derives only execution state. No bespoke authoritative cursor or session table is introduced.

A checkpoint is a versioned snapshot of a reducer state **through an inclusive acknowledged log offset**, bound to run identity, the recorded workflow/reducer version and acquisition/attempt history. The offset is a per-run sequence, not a timestamp or gate-name count. Snapshot and referenced workspace/session artifacts must describe the same accepted prefix; a missing artifact, corrupt snapshot, unsupported version, impossible offset, identity mismatch or unavailable required history refuses continuation. Restore from an earlier verified snapshot/full log only when the required history exists. Do not guess a cursor from plugin status or invent engine context. A snapshot is a cache that can be rebuilt from the log, never a second authority. Snapshot creation can be best-effort when complete required log history remains available; a failed snapshot cannot make an uncommitted fact true.

Replay folds the snapshot and suffix into derived state without invoking any engine, gate, reporter, plugin hook, provisioning/dehydration/cleanup operation or other side effect. Repeated replay yields the same derived result and zero external calls. Logged engine/tool assertions remain evidence at their original level. Replay does not automatically grant a lease or authorize a previously blocked transition.

Resume first reconstructs, validates required artifacts/versions and obtains live authority under ADR 0020. It then executes only remaining work according to recorded successful stage visits and accepted gate facts. Rejection-driven reruns and human redispatch are new authorized executions, not replay. A completed engine invocation with pending gates resumes those gates without re-running the engine when required evidence exists. A fully confirmed terminal run performs no execution. A started external side effect with no trustworthy completion receipt is uncertain: do not automatically re-execute it; reconcile through an authoritative provider receipt/idempotency contract or an explicit recovery decision. Session references alone are not proof of restorable session context. Engines without continuity must have an explicit compatible context restoration boundary; this release supplies none.

Redispatch remains a fresh audit work session and re-earns rejecting gates under `docs/architecture/daemon-stdio-protocol.md:Workspace contract on escalation`, with start-state ownership from ADR 0015 and run/attempt identity from ADR 0020. It must not silently inherit a preceding attempt's gate passes as authorization. A future replay-based continuation is a separate operation with explicit recovery authority and recorded definition identity.


## Consequences

The terminal payload names the retained branch/head/base delivery under KB
`5c77b149`, without remote push or deciding merge/pull-request integration.
Worktree cleanup cannot orphan the named delivery, and partial provisioning
cannot authorize execution. Reachability enforcement remains the trust fix's
responsibility.

The single-shot seam gives placements one reporting boundary while retaining the
existing required acknowledgment, terminal ownership, retention and revision
contracts. Required-event failure remains visible, typed and closed; optional
telemetry and snapshot saves may be incomplete. A failed optional observation
cannot waive a required check or claim complete trace delivery.

Later, the log supplies one source of execution truth and snapshots become
rebuildable optimizations. Recovery requires compatible definitions/reducers,
required history and artifacts, trustworthy receipts and live authority. An
append key does not establish exactly-once external effects: uncertain effects
need reconciliation, not automatic re-execution.

Neutral core owns execution events and derived views; plugins own domain
projections. The EventSink/envelope leaf package must not depend on core/worker.
Out-of-tree consumers must adopt the core contract and preserve typed error
classes and optional-interface absence. Host wrapping does not change the frozen
[external-executor stdio protocol](../architecture/executor-stdio-protocol.md)
or introduce another framing implementation. Runtime attestation is not supplied
merely by publishing an evidence-level field.

This record introduces no code, durable store, schema migration, resume command,
authoritative cursor/session table or later-release implementation plan. No ADR
index or generated-region change is required solely for this document.

## Alternatives

- **Bespoke stage-cursor or session table:** a second authority, contrary to KB
  `361d704c`; cursor and session context must be derived from log facts.
- **Task-keyed stream:** excludes taskless runs and conflates run/attempt identity
  with optional plugin correlation.
- **Every event best-effort:** permits unaudited disposition and advancement past
  unknown writes, contrary to ADR 0012 and KB `fd12fc07`.
- **Every observation/snapshot save required:** changes optional trace and
  checkpoint availability behavior without providing required control evidence.
- **Engine-reported success as gate authority:** confuses assertion with observed
  evaluation or authenticated attestation, contrary to KB `206e9033`.
- **Replay through mutable event handling:**
  `internal/daemon/event/processor.go:Processor.Process` invokes effectful
  handlers such as `internal/daemon/event/processor.go:Processor.handleComplete`
  and `internal/daemon/event/processor.go:Processor.handleFailed`; replay must
  perform zero external calls.
- **Build the durable log now:** outside the single-shot release boundary; the
  seam and current-reporters adapter are the normative implementation now.
- **Closed engine-specific schema:** contradicts KB `206e9033` and prevents open
  producer extensions and export.
- **Release a run after progress failure without its ordinary Fail, continue
  after unavailable progress, or read back to reconcile:** rejected by KB
  `b35f6e7b` and `aba951ca`. Keep refusal classes distinct and use the sole
  finalizer outcome.
- **Stop the entire daemon by default after terminal refusal:** rejected by KB
  `cf516e97`; default continued polling and the restricted optional hook remain.

- **Push the result to a remote:** rejected by KB `5c77b149`; it requires remote
  credentials and an outward-facing action. The run retains local delivery only.
- **Omit the result reference or defer delivery:** rejected by KB `5c77b149`;
  a workspace-result Complete must name its reachable retained branch/head/base.
