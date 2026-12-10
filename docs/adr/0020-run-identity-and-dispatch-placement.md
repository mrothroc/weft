# ADR 0020 — Run identity and dispatch placement

- **Status:** Accepted; operator decisions KB `82b8622c`, `3893b841`, `261d7fc9`, `2d737ecc`, `8e7f3479`, `5c77b149`.
  Amended 2026-12-04 (KB `d84d0e5e`): fleet result-ref push exception.
  Amended 2026-12-04 (KB `d7fe8974`): core SSH launcher for the self-hosted pool.
  Amended 2026-12-04 (KB `4df03821`, KB `51df8bbd`): named plugin placement providers.
  Amended 2026-12-06 (KB `def8a8fd`): dispose of failed, undelivered, unmoved lease branches.
  Amended 2026-12-07 (Accepted, operator ratified 2026-12-07, KB `b3437363`): coordinator landing.
- **Date:** 2026-10-12
- **Author:** `codex-ss-dispatch`; design and ADR authorship are continuous under ADR 0001.
- **Decider:** operator, following independent review.
- **Related:** [ADR 0001](0001-design-primer-authorship-continuity.md), [ADR 0009](0009-active-project-workflow-dispatch.md), [ADR 0010](0010-worker-no-provider-fails-closed-per-binding.md), [ADR 0012](0012-runner-runtime-unavailable-policy.md), [ADR 0014](0014-task-status-is-a-hint-at-enqueue.md), [ADR 0015](0015-plugin-owns-status-to-state-mapping.md), [ADR 0018](0018-workspace-binding-neutral-environment.md), [ADR 0019](0019-execution-model-and-placement.md), and [ADR 0021](0021-run-event-log-and-resume.md), run event log and resume (**D_ADR2**, independently authored).
- **Source snapshot:** Main `b6e2f89c3`, including merged C1 and ADR 0021. Every current-code citation below was re-verified against this tree. This record decides behavior; it introduces no runtime implementation.


> As-built update: The scheduler row in the original context snapshot below is historical. Scheduler executions now use Service pool admission, durable occurrence identity and worker acquisition fencing. The former local flat scheduler path is removed; §6 remains authoritative for a run without a workflow.

## Context

KB `82b8622c` and ADR 0019 establish one execution model: an agent executes a plugin workflow with its stages and gates, independent of placement. KB `3893b841` pulls the guarded single-shot path forward into the **Single-shot workflow run** release. Scheduler conversion remains later work; stage-specific engines and session continuity remain Stage execution E; log-based recovery remains Run event log F.

The inspected paths still differ:

| Current fact | File:symbol evidence |
| --- | --- |
| MCP `daemon run` selects an executor, optionally constructs a model override, calls `Execute(ctx, root, quest)`, and drains events synchronously without workflow execution or task lifecycle. It uses synthetic task labels, not a distinct run identity. | `internal/mcp/daemon_run.go:DaemonTool.handleRun`, `internal/mcp/daemon_run.go:adhocRunTaskID` |
| The gated scheduler hydrates, claims, constructs a lease whose token is the task ID and whose workflow is absent, then calls the flat runtime. Its returned events present outcomes without another provider terminal report. | `internal/daemon/scheduler/runtime_dispatch.go:RuntimeDispatcher.DispatchWithContext`, `internal/daemon/scheduler/runtime_dispatch.go:RuntimeDispatcher.runtimeReceiptEvents`, `internal/daemon/scheduler/runtime_dispatch.go:RuntimeDispatcher.runtimeOutcomeEvents` |
| CLI dispatch invokes an MCP adapter over enqueue. A prompt requires a project and becomes a plugin task before submission. | `internal/cli/tasks_dispatch.go:dispatchParamsFromFlags`, `internal/cli/tasks_dispatch.go:runTasksDispatch`; `internal/mcp/daemon_dispatch.go:DaemonTool.DispatchTask`; `internal/daemon/dispatch/enqueue.go:Service.PrepareEnqueue` |
| C1 owns dispatch preparation, a settings snapshot, submission and dispatch-session ownership outside MCP. | `internal/daemon/dispatch/service.go:Service`, `internal/daemon/dispatch/service.go:Service.SnapshotConfig`; `internal/daemon/dispatch/enqueue.go:Service.PrepareEnqueue`; `internal/daemon/dispatch/redispatch.go:Service.PrepareRedispatch`; `internal/daemon/dispatch/prepared.go:PreparedEnqueue.Submit`, `internal/daemon/dispatch/prepared.go:PreparedEnqueue.FinalizeSession`, `internal/daemon/dispatch/prepared.go:PreparedRedispatch.Submit`, `internal/daemon/dispatch/prepared.go:PreparedRedispatch.FinalizeSession` |
| Worker execution captures an acquisition, starts renewal, guards effects, and selects the workflow or flat runner. Heartbeat refusal revokes handles; successful heartbeat drives rolling renewal. | `core/worker/loop_lease_loss.go:WorkerLoop.captureExecution`, `core/worker/loop_lease_loss.go:WorkerLoop.runTask`, `core/worker/loop_lease_loss.go:WorkerLoop.executionLoop`, `core/worker/loop_lease_loss.go:WorkerLoop.consumeHeartbeat`; `core/worker/loop.go:WorkerLoop`, `core/worker/loop.go:WorkerLoop.heartbeatLoop`, `core/worker/loop.go:WorkerLoop.runTaskBody`; `core/worker/loop_renewal.go:WorkerLoop.startLeaseRenewal`, `core/worker/loop_renewal.go:WorkerLoop.renewLiveLeases` |
| The lease separates token, generation and execution correlation, but still requires task-shaped input. The contract carries flat gate names; the runtime has no workflow interpreter. | `core/executor/runtime.go:TaskLease`, `core/executor/runtime.go:TaskContract`, `core/executor/runtime.go:RunnerRuntime` |
| The local queue is keyed by its queue-row ID, separate from task_id. Enqueue generates that ID; LeaseTask returns the row ID as LeaseToken. Active authority checks row ID, generation, leased state, expiry and root inside the mutation. The insertion has no task-ID uniqueness/dedup guarantee. | `plugins/weft-local/internal/storage/sqlite/schema.go:schema` (`task_queue`); `plugins/weft-local/internal/storage/sqlite/queue.go:SQLiteTaskLeaser.Enqueue`, `plugins/weft-local/internal/storage/sqlite/queue.go:SQLiteTaskLeaser.LeaseTask`; `plugins/weft-local/internal/storage/sqlite/queue_authority.go:leaseLivenessPredicate` |
| Terminal reporting and confirmation-versus-loss already have one owner, distinct from dispatch-session finalization. | `core/executor/run_finalizer.go:RunFinalizer`, `core/executor/run_finalizer.go:RunFinalizer.Finalize`; `core/worker/loop.go:WorkerLoop.newFinalizer`; `internal/daemon/dispatch/prepared.go:sessionOwnership` |

The task text's queue-key premise is corrected: **task_queue.id is the primary key, LeaseToken is that queue-row ID, and lease_generation fences its acquisition; task_id is a separate association, not the queue key.** Evidence: `plugins/weft-local/internal/storage/sqlite/schema.go:schema`, `plugins/weft-local/internal/storage/sqlite/queue.go:SQLiteTaskLeaser.LeaseTask`, and `plugins/weft-local/internal/storage/sqlite/queue_authority.go:leaseLivenessPredicate`. A work session, queue row, lease token, execution correlation and run are different identities. The scheduler's task-as-token construction cited above is a separate transitional adapter, not evidence about the local worker queue.

KB `055b8155`, **“Prefer enqueue over dispatch for daemon task routing”**, prefers asynchronous enqueue for worker routing and leaves synchronous dispatch retirement open; it does not choose delegation versus refusal for the surviving `daemon run` surface. KB `b0c8ea58`, **“MCP worker surface is observe+dispatch only in v1 (no start/stop lifecycle)”**, keeps worker lifecycle CLI/human-owned. The agent-provisioned-compute deferral is in its rationale, not its title. Neither record grants permission to start workers, terminate human-owned workers, or purchase remote capacity through an ad hoc run.

The supplied KB records `82b8622c`, `055b8155`, `b0c8ea58`, `3893b841`, `361d704c`, `206e9033`, `0f7e0fa5`, `d0c4a048`, and `5c77b149` all have `outcome_status: proposed`. The operator explicitly made KB `5c77b149` binding despite that serialized status. The human-decided entries and ratified ADRs establish the standing direction; the open legacy choices are not silently promoted to ratified decisions. Live KB search and its positive control could not initialize the selected provider, so this analysis relies on the supplied records and local ADRs, not a claim that no other KB record exists.

KB `5c77b149`, **“A dispatched workflow run's result is a named, retained branch; completion is refused when the result is unreachable”**, supplies a binding delivery contract. The operator's corrected pilot account is delivery failure: correct work was committed in a real managed worktree, but the result was not delivered or retained for integration. The earlier empty-workspace explanation in release briefing is withdrawn as that pilot's diagnosis; this historical account is attributed to KB `5c77b149`, not claimed as a new runtime measurement here.

## Decision

### 1. Run identity is distinct from task identity — NORMATIVE

A **run** identifies one accepted execution request, whether task-backed or taskless. The neutral dispatch admission authority orchestrated by `internal/daemon/dispatch/service.go:Service` **mints its opaque run ID once after validating the request and before the first placement submission/acquisition request**, records it with the prepared request, and carries it through admission, output, reporting and the sink boundary. This is decided ownership, not a claim that C1 already has a run-ID field (`internal/daemon/dispatch/service.go:Service`). A prepared identifier becomes an accepted run only after admission confirms acceptance; a preparation refusal is not successful execution. Replays of the same admission key return/reuse the same run ID rather than mint another. The ID is not a task ID, synthetic task label, session ID, queue row or bearer token. Multiple independent runs may refer to one plugin task, subject to its exclusivity and lifecycle policy.

An **attempt** is the one-based execution-authority epoch within a run. The acquisition authority allocates attempt 1 when it first binds an authenticated grant to the run, before giving the sink its writer binding. Every new acquisition of that same run, including a new lease generation, allocates the next attempt even if it later fails bootstrap admission. Refusal before a grant consumes no execution attempt. Post-grant admission failure may be observed under its allocated attempt without authorizing engine effects. Renewal, same-grant reconnection, gate revisions and transport retries do not allocate attempts. Runtime attempt is distinct from plugin task/redispatch counters, gate evaluation ordinals and revision usage.

**Intentional REDISPATCH — operator decision KB `8e7f3479`:** accept it as a **new run**, linked explicitly to its predecessor run when that context exists, with its own first acquisition at attempt 1. It changes the accepted execution request (for example its model or human-answer context) after the prior acquisition ended, and retains the already-required fresh audit session. A retry of that redispatch submission uses its original new-run ID, audit session and KB `d0c4a048` key; it is not another intentional redispatch or another attempt. KB `8e7f3479` settles the run boundary as recommended; the Alternatives section records the considered choices. The fresh-session and retry-identity rules remain unchanged. A new grant retry within either run still allocates the next acquisition attempt. Redispatch with no historical run mapping creates a new run without inventing a predecessor from the task ID.

A task reference is optional opaque plugin context. An ad hoc prompt can become a run without creating an SDLC task or release. Task policy, task storage, design enforcement and completion locks remain plugin concerns. A taskless run uses neutral acquisition and run reporting; it must not call plugin task mutations with a fabricated task ID. Task-backed runs still require the plugin's ownership and completion protection. Unsupported taskless admission refuses before effects rather than borrowing an unrelated task lease.

The run ID is correlation, not authority. Each acquisition additionally has a lease token and generation, authenticated owner/scope, and its already-resolved run/attempt binding. Execution correlation identifies an invocation and cannot replace either run or attempt. The sink receives these facts from admission; it never derives them from TaskID, ExecutionID, RetryCount or lease_generation. This ADR owns dispatch/redispatch identity and acquisition-attempt rules. D_ADR2 owns event/log persistence, schema, checkpoint interpretation and resume-from-log mechanics; Run event log F must consume the run/attempt rules here when authorizing continued execution, not redefine them. No resume cursor, recovery authorization, pending-report replay mechanism or storage table is chosen here. The single-shot release requires these facts at the shared seam and ad hoc boundary; migration of all legacy queue/scheduler shapes remains later work. The intentional redispatch run boundary is now an explicit operator decision, KB `8e7f3479`, with no change to the recommended semantics.

### 2. One dispatch operation selects placement — NORMATIVE for ad hoc; later placement migration is ADVISORY, non-blocking

Extend the C1 use case in `internal/daemon/dispatch`, using its `Service`, `SnapshotConfig`, preparation/submission boundary and session ownership pattern. MCP and CLI decode and render; neither owns a second executor path. The run-once seam consumes a prepared, leased run. Preparation is not execution permission, and queue acceptance is not terminal completion.

The conceptual placement choices are:

| Placement | Admission and execution |
| --- | --- |
| `pool` | Submit to the selected provider's local queue or remote registered-worker control plane. The provider owns routing and capacity. Remote transport is plugin-supplied; core has no remote fleet client. |
| `adhoc` | Acquire only the requested run and execute once in the foreground through the run-once seam, with active renewal and loss protection. Do not poll a pool, register a managed worker, or perform remote credential lookup. |
| cloud placement | Supplied and validated by an enabled placement plugin. No host-owned cloud implementation or implicit fallback. Its eventual dispatch adapter must use the same guarded seam. |

**Amendment (2026-12-04, KB `d7fe8974`).** Submit local and self-hosted SSH
runs to the core-owned default pool. Core owns the queue, lease authority and
capacity for those placements. For SSH only, core launches an enrolled worker
through OpenSSH and exchanges the existing framed stdio protocol on that
channel. Hosted queue routing, capacity and remote transport remain
provider-supplied. Core exposes no fleet network listener.
See [ADR 0025 § 2](0025-self-hosted-worker-fleet.md#2-workers-connect-over-coordinator-launched-ssh).

**Amendment (2026-12-04, KB `4df03821`, KB `51df8bbd`): named placement providers.**
This normative amendment supersedes the “cloud placement” row. The design was
approved in review session `91ee0a60`.

| Placement | Admission and execution |
| --- | --- |
| Named provider placement | An enabled, trusted plugin supplies an explicitly selected `placement:<name>` capability. The single dispatch operation uses a registered name, the public placement-provider enqueue and workspace authority contracts, and the shared guarded `RunOnce` seam. |

Core resolves the active workflow and the task owner's start state, checks the
placement's capabilities, and freezes admission identity and execution settings.
The v1 profile refuses the shipped `software-engineering` workflow before any
effect. Explicit placement selects only that provider. Omitted placement and
legacy push targets retain pool routing. See [ADR 0022](0022-stage-execution-settings-and-session-continuity.md).

V1 requires the placement provider to own the task lifecycle. Refusals happen
before any effect and say who decided: the host refuses with
`PLACEMENT_UNREGISTERED` or `PLACEMENT_PROVIDER_DISABLED`, and with the
non-retryable `PLACEMENT_TASK_OWNER_MISMATCH` when the selected provider is not
the pinned task owner. The provider refuses with `PLACEMENT_PROVIDER_REFUSED`,
whose `provider_code` belongs to the provider alone. The provider stages the
workspace for the accepted run, then claims the task through owner policy before
the run becomes eligible for a grant.
Core owns the shared workflow and authority contracts. The provider owns the
remote control plane and transport.

An exact admission-key replay returns the same run and resumes any pending
upload. The provider releases the staging hold if no workspace is committed
within 30 minutes of acceptance. It preserves the run identity and reports
`PLACEMENT_WORKSPACE_EXPIRED`. The worker runs under the exact provider grant
and renewal authority. Lease loss cancels execution and settles through the
sole `RunFinalizer`.

Queue acceptance and terminal confirmation are separate. V1 accepts the
provider's authenticated, lease-fenced `Complete`. The host durably records
the typed outcome and provider attribution before presenting it. Explicit-empty
and over-size classifications are provider reports as well. The operator accepts
the risk that a provider defect reports success while work is lost. This profile
makes no verified delivery claim. Patch publication remains optional, and the
workspace-result rules below apply wherever that policy is selected.

The self-hosted fleet uses the promoted public worker codec subset with its
own pool and lease authority ([ADR 0025](0025-self-hosted-worker-fleet.md), Accepted).

Keep existing pool selection as the omitted-placement compatibility default. `--placement adhoc` is explicit and must succeed with only the bundled local provider, even when a plugin supplying cloud placement is installed but disabled or remote settings are unreachable. Owner selection still follows declared capability/trust and surfaces restart-required errors. Placement must not be inferred from credentials or storage mode.

The task-backed CLI shape is `weft tasks dispatch <task-id> --placement adhoc --executor <engine> [--model <model>] [--workflow <name>] [--root <source-root>]`. Its prompt form is `weft tasks dispatch --prompt <text> --placement adhoc --executor <engine>` with those same optional flags; ad hoc prompt admission must not require `--project-id` or create a task. Legacy pool prompt task creation remains plugin-adapted compatibility behavior. A root selects source context for provisioning, never permission to execute in the live checkout. CLI help and exit mapping belong to the later CLI task: completed is zero; typed failure, escalation, interruption, lease loss and unconfirmed delivery are nonzero.

**Result delivery — NORMATIVE (KB `5c77b149`).** For the dispatched persistent-project and single-shot runs covered by the ruling, prepare a per-lease named result branch in the source repository and capture its base commit before engine execution. The outcome carries a resolvable repository reference, result branch name, head commit and base commit so the coordinator/operator can inspect changes relative to that base. A taskless run does not waive this delivery contract. If the requested workspace cannot provide a resolvable base and named retained result branch, refuse that execution shape before work rather than claim successful delivery through a detached/orphaned workspace.

Before accepting completion, validate that the branch resolves to the reported head and the reported base/head commits are reachable in the named repository. Record/acknowledge this delivery fact through the shared outcome/reporting path before cleanup; path-only output or an unattached commit hash is insufficient. Refuse completion when the result is unreachable or the required check cannot be confirmed. Return/select one typed non-success through the existing finalizer contract before submitting Complete; do not submit Complete and then a second terminal report to compensate for missing delivery. Whether a zero-change result satisfies task acceptance remains plugin/gate policy; head equal to base does not by itself prove work occurred. Preserve the branch as the delivered result independently of workspace teardown. The run never pushes it or integrates it into the source checkout; integration/PR/merge remains with the coordinator/operator.

**Amendment (2026-12-04, KB `d84d0e5e`).** A self-hosted fleet run is the one
exception to "never pushes" here and to "Runs do not push or integrate" in
§ Consequences. The worker prepares the named result branch in its own
managed copy at the frozen base and pushes exactly one create-only,
attempt-named ref, `refs/heads/weft/results/<run>/attempt-<N>-g<G>`, to the
configured result remote. It never pushes to main or another source ref, never
force-pushes and never deletes a ref. The coordinator verifies that ref, head and base
before accepting completion, and integration stays the coordinator's.
Local-pool and ad hoc runs remain no-push. See
[ADR 0025](0025-self-hosted-worker-fleet.md) § 4.

`placement=adhoc` and the CLI must surface the branch, base, head and repository reference with the typed terminal outcome. Interruption/loss/refusal surfaces known partial result references and retention reasons without asserting completed delivery. This outcome contract is normative now; concrete report fields, retention adapters and CLI formatting belong to the later seam/placement/CLI implementations, and event-envelope representation remains D_ADR2's decision.

MCP's existing `daemon action=enqueue` is a compatibility transport for this dispatch operation: add `placement=adhoc`, accept `task_id` or `prompt`, and forward `executor`, `model`, `workflow`, and `root` to the same use case. Its historical action spelling does not require queueing for ad hoc placement. No second `run` implementation is introduced.

Resolve the active workflow at dispatch time through ADR 0009's shared loader; retain original YAML, collisions and invalid-file refusals. For task-backed workflow starts, preserve ADR 0015's plugin ask, process-name agreement, and distinct absence/decline/method-missing outcomes. Never infer start state from a status in the host. Without a plugin mapping, a resolved definition starts at its initial state. Preserve ADR 0014's refusal of unknown explicit lease states. Decision 6 governs actual workflow absence.

Pool redispatch still requires consumer liveness before session/reopen writes; current evidence is `internal/daemon/dispatch/redispatch.go:Service.PrepareRedispatch` and `internal/daemon/dispatch/liveness_evaluation.go:EvaluateConsumerLiveness`. The liveness evaluator preserves wrapped restart errors by matching the structural `DaemonRestartRequired() bool` behavior with errors.As; `internal/plugin/daemon_restart.go:DaemonRestartRequirement` declares that behavior and `internal/plugin/daemon_restart.go:DaemonBindingsChangedError.DaemonRestartRequired` supplies it. This does not require a plugin-routing import in dispatch (`internal/daemon/dispatch/liveness_evaluation.go:EvaluateConsumerLiveness`). Ad hoc admission proves its own lease and renewal capability instead of asking whether a queue worker is alive. It must not fake a worker pulse or globally weaken the pool guard. Adding ad hoc redispatch/resume is outside this release unless separately authorized.

#### Coordinator landing

**Amendment (2026-12-07). Status: Accepted (operator ratified 2026-12-07, KB `b3437363`).**
Weft provides an explicit land step for the coordinator or operator to invoke
under separate integration authority. It consumes a retained result after
dispatch and can conditionally update the target through the authorized Git
provider. A run never integrates or receives target write authority. Local
and ad hoc runs never push. The accepted fleet exception covers only the
create-only named result ref. The existing result retention and branch
disposition rules govern the original delivery independently of landing.
The task provider owns any lifecycle decision based on the confirmed
integration. See [Result landing](../architecture/result-landing.md).

### 3. Scheduler becomes a dispatch producer — ADVISORY, non-blocking

Unified dispatch D may make this guidance normative after reviewing its provider contracts. No scheduler conversion, new frontier protocol or durable dedup implementation is required for this release's approval.

The proposed transfer rules are:

1. A frontier claim authorizes selection and one dispatch submission; it grants no engine, gate or terminal-write authority. Derive a stable admission key from the provider's frontier occurrence, retain it with the prepared run, and use it across retries. A new intentional occurrence gets a different key; task ID alone cannot distinguish it. **Amendment (2026-10-17):** for redispatch, KB `a949ea1b` defines the default occurrence key as an unambiguous versioned encoding of `(task ID, pending escalation ID)`. Use the existing `admission_key`, with no second wire field. A new escalation is a new occurrence; a caller-supplied admission key remains supported.
2. Keep frontier authority alive until the provider confirms acceptance. On acceptance, transfer execution ownership to the queued/ad hoc run and release/acknowledge the frontier as **submitted**, not completed. Failure to acknowledge the frontier must replay the same admission key and return the same accepted run rather than spawn another.
3. A definite pre-acceptance rejection may release/nack and compensate. An unknown submission outcome must be reconciled/retried with the same key; do not reopen, abandon accepted session ownership or compensate blindly. Providers must make acceptance and key association atomic or supply an equivalent durable reconciliation contract.
4. Worker acquisition grants the sole execution authority. Generation changes fence old holders; frontier expiry cannot revoke or duplicate an accepted run. Plugin admission/locks prevent pool and ad hoc paths from concurrently executing the same exclusive task.
5. Terminal lifecycle is reported once through the run's finalizer and fenced provider. Scheduler notifications consume confirmed outcomes to recompute dependencies; they do not replay complete/fail/escalate. Duplicate notification delivery is harmless by run/outcome identity. An unconfirmed terminal write remains unknown, never success or permission to submit another failure.

**Amendment (2026-10-17):** KB `a949ea1b` clarifies KB `d0c4a048`'s "task ID plus redispatch attempt" as `(task ID, pending escalation ID)`, superseding this paragraph's earlier provider redispatch counter wording: no such counter exists, and gate `attempt_count` is an unrelated evaluation ordinal. Providers deduplicate the existing `admission_key`. Definite rejection compensates back to escalated with the same escalation pending, so the next try keeps the same key; unknown acceptance retries that key without compensation. Retries preserve the admission journal record and run, while a new escalation gives the intentional redispatch a new run under KB `8e7f3479`. Neither RunID nor the new run's acquisition attempt 1 supplies occurrence identity.

C1 is a pattern to extend, not proof that this already exists: `internal/daemon/dispatch/prepared.go:sessionOwnership.submit` transfers on nil error and blocks a second in-memory submission; `internal/daemon/dispatch/redispatch.go:Service.submitRedispatch` restores on any submission error. Neither establishes durable provider dedup or rejection-versus-unknown classification. Their later change belongs to the corresponding unified-dispatch/redispatch work.

### 4. Ad hoc is leased execution with an active heartbeat — NORMATIVE

An ad hoc run must have equivalent protection to `core/worker/loop_lease_loss.go:WorkerLoop.executionLoop`, using the shared mechanisms extracted by the run-once seam. It is not protected merely because a request context can cancel.

Admission captures resolved run/attempt/acquisition identity, opaque token and generation, finite positive TTL and renewal cadence, a renewing authority, process-tree cancellation and a per-lease workspace with the named result branch/base from decision 2. The acquisition authority supplies an authenticated run-to-acquisition writer binding that the sink can validate; a caller-supplied run label is not sufficient authority. Task-backed admission also obtains the plugin's exact task ownership/completion guard before engine effects. Taskless authority may be locally supplied through neutral ports; it is not a managed-worker registration. It must expire independently when heartbeats stop.

Provisioning must finish successfully before handing the workspace to an engine. A provisioner returning both a workspace and an error is partial provisioning, not an executable workspace; refuse, admit no engine/gate effect, and preserve or dispose of partial allocations only under the existing authority/recovery rules. This is normative under KB `5c77b149`, not a new raw execution fallback.

The seam owns the active renewal runner used by both WorkerLoop and ad hoc execution. It performs bootstrap renewal before execution, rolls authority from valid acknowledgments with bounded RPC deadlines, processes refusal/loss, and watches confirmed expiry even if the renewal driver stops. No heartbeat acknowledgment alone extends authority without renewal. A run longer than one TTL remains valid only while renewal succeeds.

Guard engine creation/execution, gates, reports, audit/checkpoint writes, workspace operations and optional forwarding interfaces with the same captured authority. Provider-side writes check generation/expiry inside the mutation; host-side checking alone cannot close a remote read/write race. Any preconfirmation loss cancels the engine's whole process tree and admits no subsequent ordinary effect, fallback Fail/Escalate or loser cleanup. Already-admitted work is cancelled; this is a fencing/cancellation contract, not an assertion that arbitrary external filesystem I/O can be rolled back.

Use the existing RunFinalizer/TerminalOutcomeLatch and one acquisition-wide RevisionBudget. Required audit acknowledgment and confirmed result reachability for completion precede terminal preparation/action. Prepared terminal delivery has the existing bounded drain window; uncertainty/refusal does not authorize another report. A confirmed terminal outcome wins over later loss without granting further execution. Checkpoint clearance and managed disposition precede authorized workspace cleanup, and cleanup must leave the named result branch and reachable commits intact under KB `5c77b149`. No run-owned cleanup may delete that delivery branch or orphan its head. If retention cannot be confirmed, hold the workspace and report the failed delivery/retention check; do not report completed and then erase the only reference. Preserve recovery and inspection holds.

SIGINT cancels execution, stops and joins the engine process tree, and yields one typed caller-visible terminal observation. Cancellation before terminal preparation can submit zero provider terminal reports; a lease loss is reported through the authority/loss channel, not an unauthorized fallback. The event sink and terminal observation shapes belong to D_ADR2. **Result-branch retention and workspace retention are separate obligations.** Retain the allocated result branch and reachable committed work for coordinator/operator inspection regardless of workspace cleanup, subject only to the unmoved lease branch exception below. Preserve the workspace/checkpoint when clearance or cleanup authority is absent, the result reference is unconfirmed, or uncommitted work/recovery evidence remains. Surface the known branch/base, last confirmed head (explicitly partial if not final), and retained workspace path/reason. Loss never permits branch creation, rewriting, or cleanup by a superseded acquisition. Authorized teardown requires existing clearance and disposition conditions. Integration and removal of retained branches remain operator policy.

#### Failed, undelivered, unmoved lease branches — NORMATIVE

Under KB `def8a8fd`, the shared finalizer may delete only its acquisition's own
local managed lease branch. All of these conditions must hold:

- The run failed, its terminal Fail was acknowledged and no work product was delivered.
- The direct branch tip and checked-out HEAD equal the captured base OID.
- The checkout is clean and process drain is proven.
- `FindUncommittedSnapshot` confirms there is no marker. Any error keeps the branch.
- Deletion uses one compare-and-swap ref transaction against the captured base OID.

Every other branch keeps retain-regardless and follows the operator removal path
for retained results. No run-owned cleanup may delete a delivered or moved branch.

### 5. Retire the raw MCP `daemon run` surface — NORMATIVE, operator decision KB `261d7fc9`

Operator decision (KB `261d7fc9`): retain `daemon run` as a documented **refusal** during transition, with no executor call. Close KB `055b8155`'s open question by directing synchronous single-shot work to dispatch with `placement=adhoc`. Migrate all in-repo internal callers/tests to the use case in the ad hoc placement task, leaving only the refusal's own contract tests. The CLI task owns the user-facing command/help.

KB `b0c8ea58` still defers MCP worker lifecycle and agent-provisioned compute. A single local foreground execution and its workspace/renewal resources are execution of the requested run, not authorization to spawn or stop a managed worker, kill a human-owned worker, or provision paid/long-lived remote capacity. MCP dispatch may select ad hoc local execution through the same guarded operation; remote compute/lifecycle permissions are not widened. The operator confirmed the recommended daemon-run fate and deferral boundary in KB `261d7fc9`; this is an explicit operator decision, not an inferred KB approval.

**Amendment (2026-12-03, KB `663a4550`).** The refusal no longer exists. It
shipped in v0.10.0 and was removed in OSS readiness 3 (#100), before Stage
execution (E), together with its route and capability entry. MCP `daemon`
`action=run` is now an unknown action and carries no migration message. The
operator accepted that early end of the transition window: the repository was
not yet public, and the ad hoc replacement had shipped and was usable. Restoring
the refusal until E, and adding a run-specific hint to the unknown-action error,
were both considered and rejected. Dispatch with `placement=adhoc` remains the
only route for synchronous single-shot work.

### 6. Keep a documented no-workflow branch inside the seam — NORMATIVE, operator decision KB `2d737ecc`

Operator decision (KB `2d737ecc`): preserve the ADR 0015 absence case and the flat contract of ADR 0012. The shared run-once seam selects WorkflowRunner when a workflow is attached and RunnerRuntime only when the lease actually has no workflow. Both branches share lease/renewal/loss, per-lease provisioning, finalization, revision-budget and event-sink protection. A supplied workflow without an interpreter refuses; a broken loader, collision, plugin decline, missing mapping method or invalid explicit state must never become flat execution.

Attempt active-file selection for ordinary task and taskless ad hoc requests; task-backed selection also consults plugin workflow policy. An explicit named workflow must resolve. Existing explicit `--force` automatic-selection bypass remains per ADR 0009; it cannot bypass an explicit workflow or provider prerequisites. Actual absence or that explicit bypass is disclosed as no-workflow execution, rather than marketed as workflow/gate enforcement. A nil mapping provider with a resolved file uses the definition initial; it does not inspect task status.

In the absent branch use the contract's actual GateNames. Nonempty attempted rosters retain truthful aggregate audit/absent-binding unavailable policy from ADR 0012; do not invent workflow edges, per-name verdicts or a synthetic SDLC default. An empty roster evaluates nothing and creates no gate verdict. This branch is never the route for a task with a selected design-then-implement workflow. The release capstone must exercise a real selected multi-state workflow.

This is an explicit compatibility exception while pursuing ADR 0019's workflow-unification target. It does not authorize placement-specific flat shortcuts for selected workflows. Eliminating absent-workflow leases or synthesizing a neutral one-stage workflow later requires a separately reviewed cutover, including flat audit and reporter compatibility; it is not silently mandated by scheduler guidance here.

**Amendment (2026-12-03, KB `a963dd9a`).** A fresh dispatch of a stored task
requires a successfully resolved workflow in either placement. The check
precedes stored-task prerequisite policy, including its force option. The flat
execution path remains available to prompt-origin requests. A pool prompt can
create its compatibility task, and a taskless ad hoc prompt can still use force
to skip automatic selection.

### 7. Transition window and served documentation — NORMATIVE, operator decision KB `261d7fc9` with decision 5

The refusal ships in **Single-shot workflow run** and remains for at least one shipped release. Removal is assigned to the **Stage execution (E)** release named in ADR 0019, never this release and never Unified dispatch D. If E ships before the minimum window or the replacement is not usable, retain the refusal and explicitly reschedule removal; do not make the surface disappear early.

The refusal must name all three: the replacement dispatch operation, its flags/parameters, and **Stage execution (E)** as the removal release. Required message content:

> `daemon run` is retired. Use `weft tasks dispatch --prompt <text> --placement adhoc --executor <engine>` (or supply `<task-id>`), with optional `--model <model>`, `--workflow <name>` and `--root <source-root>`. MCP callers use `daemon action=enqueue placement=adhoc` with `prompt` or `task_id` and those same parameters. `daemon run` will be removed in Stage execution (E), after at least one shipped release of this transition.

The ad hoc replacement and this transition must ship together; no released refusal may name an unavailable replacement. Update served dispatch/supervision docs and tool/help descriptions when the transition is implemented. The ADR documentation task may add a clearly labeled planned-transition note after approval, but must not claim the refusal, CLI flags, taskless admission or guarded ad hoc execution already ship. No abrupt removal is allowed.

**Amendment (2026-12-03, KB `663a4550`).** The window ended early. The refusal
was removed in OSS readiness 3 (#100), not in Stage execution (E), and the
required message above is no longer served. The removing change relied on the
minimum-window condition alone (one shipped release, v0.10.0, with a usable
replacement) and did not meet the assignment of removal to E. The operator
accepted the result rather than restore the refusal, for the reasons recorded
in the decision 5 amendment. The paragraphs above remain as decision history;
they no longer describe the shipped surface.

### Contract with D_ADR2 — NORMATIVE; items 2 and 4 are operator-confirmed by KB `8e7f3479`; item 7 is operator-confirmed by KB `2d737ecc`

Each assumption is answered explicitly; this subsection assigns identity/admission facts to ADR 0020 without deciding D_ADR2's log implementation.

1. **Confirm — opaque run ID, optional task association, run-keyed trace including taskless runs.** The neutral dispatch admission authority under Service mints the run ID once after request validation and before first submission/acquisition, as decision 1 specifies. The sink/log consumes that ID, never a task-derived identity. D_ADR2 owns the log schema and storage, not ID minting. Reason: task identity neither distinguishes runs nor exists for all runs.
2. **Confirm the ownership; refine REDISPATCH — new run, operator decision KB `8e7f3479`.** An attempt is an acquisition epoch allocated by acquisition authority before writer binding; first grant is attempt 1. Intentional redispatch creates a fresh run with attempt 1, a fresh audit session and an explicit predecessor link when available; submission retries preserve that run/session/key. The sink receives already-resolved run and attempt, never derives them from TaskID, ExecutionID, RetryCount or lease_generation. Reason: fresh operator-directed execution and transport retry must remain distinguishable. KB `d0c4a048` fixes redispatch submission dedup, not this run boundary. Resume-from-log authorization/restore mechanics stay D_ADR2/F's, using these identity rules.
3. **Confirm — renewal preserves acquisition, attempt and stream.** Every new acquisition of a continuing run allocates its next attempt; a changed lease_generation requires that new attempt and a new authenticated writer binding before appends. Reconnection under the exact same still-live grant retains its attempt. The authority revokes/fences the prior binding; no sink inference or reuse of a stale writer is allowed. Reason: generation identifies authority epochs, not log identity, and renewal is not a fresh grant.
4. **Confirm — sequence is run-wide across acquisition attempts and never resets.** A new run created by intentional redispatch starts its own independent sequence stream under operator decision KB `8e7f3479`. A new attempt of an existing run continues the same stream; renewal and rebinding do not reset it. D_ADR2 owns sequence allocation/append ordering and duplicate/error semantics. Reason: a run-wide trace must not become ambiguous at an acquisition boundary.
5. **Confirm — ad hoc has queued-equivalent lease/heartbeat/loss authority and authenticated run-to-acquisition binding.** Admission supplies run, attempt and captured authority to the shared seam and sink; validate them against the authority rather than trust labels. Loss cancels execution and fences writes; no unauthorized fallback report/cleanup. Reason: placement cannot weaken writer fencing or result ownership.
6. **Confirm — placement and dispatch/start timestamps are neutral seam facts.** Dispatch stamps the chosen placement and the timestamp of the first submission/acquisition request once, preserving them across retries. The seam records run-start once per invocation, after usable provisioning and before the first engine or gate effect, with `start_scope=invocation`. It forwards these invocation-scoped facts explicitly to telemetry/reporting. An invocation refused before start has no run-start value; never substitute dispatch time or derive it from task status, logs or IDs. Preserving an original run-start across attempts is resume, deferred to the run event log implementation (F). In this release each acquisition records its own start and makes no claim to be the original. D_ADR2 owns encoding/persistence. Reason: queue delay and execution time must remain independently observable.
7. **Confirm — decision 6 selects absent-workflow execution; D_ADR2 reporting/failure rules apply to either selected branch.** The operator decision (KB `2d737ecc`) keeps RunnerRuntime for actual workflow absence and WorkflowRunner for a supplied workflow, under the same authority, finalizer, retained-result and sink contract. Missing/invalid workflow support refuses rather than downgrades. If the operator selects another absence policy, change that policy here and relay it; do not change the shared reporting/failure contract. Reason: absence affects execution interpretation, not trace integrity, delivery reachability or lease protection.

## Consequences

**Enabled.** One task-backed or taskless run is executed in the foreground without a pool worker or remote dependency. Selecting a workflow retains its stages, gates, plugin start-state policy and design authorship continuity. The host owns neutral run/lease/placement/workflow mechanics; tasks/releases/designs and their policy stay in plugins.

**Delivered result.** KB `5c77b149` requires the typed outcome and ad hoc/CLI presentation to identify a named, retained branch and its head/base in a resolvable repository. Completion is refused if that result is unreachable or the check is unconfirmed. Workspace teardown cannot delete the delivery branch; interrupted/uncommitted/recovery material may additionally require workspace retention. Runs do not push or integrate. Coordinator/operator integration is explicit and a project checkout remaining unchanged before integration is expected, not proof the engine did no work.

**Identity interoperability.** D_ADR2 receives run/attempt, authenticated acquisition binding, placement and dispatch/start facts already resolved. Renewal keeps the stream; new acquisitions get new attempts and writer bindings. The operator confirmed the new-run redispatch decision in KB `8e7f3479`; the earlier design review and redispatch counters are not its decision authority.

**Required cost.** The seam and ad hoc implementation must provide renewable task-optional authority and neutral reporting, rather than reusing a task-required decoder with invented IDs. Core contract/wire changes require host/bundled peers to ship together and out-of-tree consumers to adopt the new contract explicitly; this ADR defines semantics, not an unversioned optional-field rollout. The docs task changes no Go, schema, protocol or runtime behavior.

**Compatibility.** Legacy pool dispatch and no-workflow leases remain usable with explicit limits. The raw MCP path becomes a discoverable refusal. (Since OSS readiness 3 it is an unknown action instead; see the decision 5 amendment.) Caller-visible cancellation/loss and unconfirmed delivery are not accepted completion, and one terminal observation does not imply a provider report was legal or delivered. Scheduler guidance imposes no release-blocking migration.

**Continuity.** ADR 0001 still requires the implementer to author and defend the design, with plugin-owned claim/approval/waiver enforcement. Foreground placement neither grants design approval nor authorizes a handoff. Stage session continuity and artifact hooks remain E; no claim is made that this ADR implements them.

**Separate decisions.** KB `361d704c` and `206e9033` are honored by supplying the seven explicit D_ADR2 contract facts to one reporting seam. Run minting, acquisition attempts and the operator-confirmed redispatch boundary (KB `8e7f3479`) are owned here; D_ADR2 consumes them. Event envelopes, log source-of-truth details, checkpoint offsets, resume cursors and recovery storage are not decided here. Cloud placement implementation, durable submission reconciliation, whole scheduler conversion, and per-stage execution remain later work.

## Alternatives

- **Use one run across intentional redispatches.** Valid operator alternative; preserves one continuous trace and requires admission to resolve the predecessor run and allocate a new attempt. Legacy redispatches without run context need an explicit migration/refusal policy; a task ID cannot stand in for the missing run. The operator selected the new-run option in KB `8e7f3479`; this alternative remains as decision history.
- **Let providers choose redispatch run boundaries independently.** Valid operator option with a declared policy, but inconsistent trace identity across placements and policy negotiation make it less suitable for a shared seam. The operator selected the fixed new-run boundary in KB `8e7f3479`; this alternative records its trade-offs.
- **Retain only the workspace, leave a detached commit, or push/integrate automatically.** Rejected by KB `5c77b149`: delivery is a reachable named retained branch, no push, coordinator/operator integration. Keeping the branch does not permit erasing uncommitted recovery material.
- **Keep task ID as run identity or create an SDLC task for every prompt.** Couples neutral execution to a plugin entity and cannot distinguish independent runs of the same task. Rejected.
- **Separate ad hoc raw executor path or a temporary pool worker.** Loses guarded workflow parity or requires registration/queue consumers for a foreground operation. Rejected.
- **Convert the scheduler now.** Adds frontier durability and provider-contract work to this release. Retain advisory transfer/dedup rules until D adopts them.
- **Delegate `daemon run` temporarily.** Valid alternative to the recommended refusal; preserves old callers, but keeps an alias and argument-translation compatibility burden. It still requires the same minimum window, docs and E removal boundary.
- **Keep `daemon run` permanently as a guarded dispatch alias.** Valid operator option; avoids removal but retains two surface names. It must contain no raw executor implementation.
- **Resolve every dispatch to a workflow, using a neutral one-stage default when absent.** Valid operator option, but changes ADR 0015's explicit no-spec compatibility case and flat audit/reporting semantics. Requires operator-ratified refinement and a defined mapping for existing GateNames; it must never synthesize the SDLC default.
- **Refuse every dispatch lacking a workflow.** Valid operator option with strongest workflow-only contract; breaks taskless/unconfigured and explicit-bypass compatibility, and needs an explicit amendment to those accepted cases.

Release sign-off concerns the **NORMATIVE** choices only. Decision 3 and later placement migrations are **ADVISORY, non-blocking**. Operator decisions 5–7 are recorded in KB `261d7fc9` and KB `2d737ecc`. Intentional redispatch run identity is now operator-confirmed by KB `8e7f3479`, completing all three operator answers. The design is approved and all operator questions are answered. C1 is merged and the source citations are verified at the snapshot above; runtime changes remain the downstream implementation tasks.
