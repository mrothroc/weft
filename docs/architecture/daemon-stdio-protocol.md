# Daemon stdio protocol — host daemon drives the SDLC plugin over the wire

The weft daemon runs agent work: it leases tasks, executes them through the
neutral executor framework, evaluates gates/preconditions, and reports results.
**Through v9 the host composed the active SDLC plugin's internals in-process** to
do this — `internal/cli/daemon_{worker,scheduler,runtime}.go` wired
`plugins/weft-local` types (`services.TaskService`, `storage.FullStore`,
`runtimeexecutor`, `runtimegates`, `workflow`, the `SDLCQueueProvider`) directly
into the host `daemon.DaemonDeps`.

**That is no longer the case.** The host daemon — in **both** worker mode and the
**default** scheduler mode — now drives the plugin **entirely over the
`core/plugin/transport` stdio protocol**:

```
$ grep "plugins/weft-local" internal/cli/daemon_worker.go \
                            internal/cli/daemon_scheduler.go \
                            internal/cli/daemon_runtime.go
# (empty — and the daemon_* entries are gone from
#  tools/lint-core-purity/testdata/allowlist-internal-cli.txt)
```

The host daemon is a **domain-neutral process supervisor + executor driver**;
all SDLC scheduling, gating, and lifecycle logic lives plugin-side and is
reached over the wire. This is the daemon slice of the no-privileged-plugin
("literal-zero") goal — see [bundled-plugins.md](bundled-plugins.md) for the P1
packaging/transport foundation and the root `AGENTS.md` for current state.

## The two daemon runtime modes

The daemon runtime still has two internal execution modes; the user-facing
`daemon` command that once selected them via `--mode` was retired (the roles are
now the top-level `weft scheduler` and `weft worker` commands). The modes remain
as the internal runtime the two commands drive:

| Mode | User entry | Runtime | What it does |
|------|------------|---------|--------------|
| scheduler | `weft scheduler start` | `internal/cli/daemon_runtime.go::defaultDaemonRunner` | DAG scheduler: computes an eligibility frontier across the task dependency graph, leases the next eligible task, runs it through the gated `Orchestrator`. |
| worker | `weft worker start` (`-d` to detach) | `internal/cli/daemon_worker.go::runWorkerMode` | Single worker: leases from an explicit queue, executes, reports. Same path a remote worker provider uses. |

Both runtimes were drained to zero plugin imports.

## Engine metrics

Weft-local declares `daemon:omega-by-model-gate-v1`. The `metrics` request
accepts optional `since` (RFC3339, positive duration or whole days such as
`7d`), `project_id` and `engine`. Supply `model` and `gate_name` together with
an engine. The optional `effort` selector matches exactly, including when
the model is unknown. Omitted project scope spans the provider store.
Explicit blank or null selectors are invalid.

Results are keyed by engine. The scalar score echoes the requested project,
model, effort and gate. Without an effort selector the scalar uses only
empty-effort evidence. Without a model it combines models and gates at
that effort. Broader reads (omitted model or effort) also return observed
`groups` sorted by model, effort and gate within each engine. A group carries
its actual dimensions. The scalar is a separate view of the same evidence.

Workflow lookups resolve scope via `task_get` on the pinned provider. Missing
capability or a mismatched echo leaves retry policy in control. See
[runner scoring](runner-contract.md#weak_engine-on-work-gate-rejection).

## Protocol surface (component `daemon`)

The table lists the methods registered on the `daemon` component by
weft-local's normal stdio startup. The host reaches them through
`internal/plugin.ComponentRouter.RouteDaemon`. Payload times use their declared
encodings (generally RFC3339Nano), durations use integer nanoseconds, and the
outer request deadline has the canonical encoding described below.

<!-- weft:generated id=daemon-stdio-methods -->
| Wire method |
| --- |
| `active_provenance` |
| `artifact_hook_contract` |
| `costs_summary` |
| `daemon_lock` |
| `daemon_unlock` |
| `dispatch_lifecycle_apply` |
| `dispatch_lifecycle_contract` |
| `dispatch_lifecycle_open` |
| `dispatch_lifecycle_read` |
| `enqueue` |
| `environment_problems` |
| `hydrate_task` |
| `lifecycle_workflow_state` |
| `list_queue` |
| `local_pending_escalations` |
| `metrics` |
| `pool_task_apply` |
| `pool_task_cancel` |
| `pool_task_contract` |
| `pool_task_inspect` |
| `pool_worktree_clearance_begin` |
| `pool_worktree_clearance_end` |
| `prerequisite_check` |
| `prompt_augment` |
| `prompt_extract` |
| `reconcile_actions_v1` |
| `reconcile_observe_gate_v1` |
| `reconcile_prerequisites_v1` |
| `reconcile_runtime_v1` |
| `reconcile_snapshot_v1` |
| `retry_classify` |
| `retry_prompt` |
| `run_continuation_v1` |
| `run_contract` |
| `scheduler_ack` |
| `scheduler_dispatch_cancel` |
| `scheduler_dispatch_contract` |
| `scheduler_dispatch_reconcile` |
| `scheduler_dispatch_transfer` |
| `scheduler_evaluate_transition` |
| `scheduler_extend` |
| `scheduler_fail` |
| `scheduler_gate_evaluation` |
| `scheduler_lease` |
| `scheduler_lease_lost` |
| `scheduler_lifecycle_apply` |
| `scheduler_lifecycle_contract` |
| `scheduler_nack` |
| `scheduler_scope_current` |
| `scheduler_scope_on_item_complete` |
| `scheduler_scope_recompute` |
| `task_adhoc_apply` |
| `task_adhoc_attach` |
| `task_adhoc_cancel` |
| `task_adhoc_contract` |
| `task_adhoc_fix_position` |
| `task_adhoc_inspect` |
| `task_adhoc_release` |
| `task_adhoc_reserve` |
| `task_adhoc_scope` |
| `task_complete` |
| `task_create` |
| `task_create_escalation` |
| `task_dispatch_config` |
| `task_fail` |
| `task_get` |
| `task_list_timed_out` |
| `task_log_progress` |
| `task_pause` |
| `task_project_process_name` |
| `task_range_position` |
| `task_release_claim` |
| `task_reopen_for_redispatch` |
| `task_restore_escalated` |
| `work_session_begin` |
| `work_session_end` |
| `work_session_release` |
| `work_session_reserve` |
| `worker_ack` |
| `worker_artifact` |
| `worker_artifact_inspect` |
| `worker_complete` |
| `worker_decline` |
| `worker_deregister` |
| `worker_escalate` |
| `worker_fail` |
| `worker_gate_evaluation` |
| `worker_heartbeat` |
| `worker_hold_workspace_recovery` |
| `worker_lease` |
| `worker_lease_lost` |
| `worker_list` |
| `worker_liveness` |
| `worker_output` |
| `worker_process_record` |
| `worker_process_recovery_apply` |
| `worker_progress` |
| `worker_register` |
| `worker_release_hold` |
| `worker_renew` |
| `worker_resolve_run_binding` |
| `worker_run_state` |
| `worker_workflow_state` |
| `workflow_start_state` |
| `workspace_recovery_discard_held` |
<!-- /weft:generated id=daemon-stdio-methods -->

| Area | Behavior | Plugin bridge | Host neutral backend |
| --- | --- | --- | --- |
| **Worker lifecycle** | Lease authority uses a token plus generation. Acquisition returns a fully hydrated `executor.TaskLease`. See [the worker lease lifecycle](worker-lease-lifecycle.md) for renewal, admission compensation, and loss notification. Gate evaluation records use the canonical [fields and outcome constants](../../core/executor/gate_evaluation.go) and snake_case wire keys. Local acknowledgment follows a transactional `task_progress.notes` audit insert. Remote durability remains unverified. | `bridge_daemon_worker.go` | `daemon_worker_plugin_backend.go` (`pluginWorkerBackend`) |
| **Worker credential** | The host owns rotation. The plugin reads `WEFT_WORKER_CREDENTIAL` and returns the rotated credential. Root-scoped derivation takes a project root and returns a child credential plus a root fingerprint that the host re-verifies. The plugin adopts the derived credential. | `bridge_daemon_worker.go` | `daemon_worker_c2_plugin_backend.go` (rotation), `daemon_worker_root_scoped.go` (derivation) |
| **Worker operator** | Credential mint and revoke and worker listing run under operator authorization, independently of the worker HS256 path. | `bridge_daemon_worker.go` | `daemon_worker_operator.go` (one-shot daemon router) |
| **Retry classification** | Maps gate violations and annotations to `AUTO_FIX`, `HUMAN_DECISION`, or `ESCALATE`, with violation indices. See [retry classification](daemon-retry-classification-protocol.md). | `bridge_daemon_retry.go` | `daemon_worker_retry_policy_backend.go` |
| **Completion lock** | The lock records its holding acquisition. A terminal report releases it transactionally, and a dead holder's lock is reclaimed. See [completion lock](worker-lease-lifecycle.md#5-completion-lock). | `bridge_daemon_lock.go`, `bridge_daemon_worker.go` | `storeTaskLocker` in `daemon_scheduler.go` |
| **Scheduler frontier** | Lease admission discovers dependencies, claims eligible work, and returns `HydratedWorkPayload`. A transient dispatch error can release the lease for retry. See [scheduler protocol](../daemon-scheduler-protocol.md). | `bridge_daemon_scheduler.go` | `daemon_scheduler_plugin_backend.go` (`pluginSchedulerBackend`, implements `daemon.Queue` and `daemon.ScopeProvider`) |
| **Gated transition** | Evaluates transition preconditions, including approved design and in-progress release, and fails closed. | `bridge_daemon_dispatch.go` | `daemon_transition_plugin_backend.go` (`pluginTransitionBackend`, routes through `process.PreconditionRouter`) |
| **Task lifecycle** | Applies gate-enforcing lifecycle effects keyed by task ID and manages work sessions. | `bridge_daemon_lifecycle.go` | `daemon_lifecycle_plugin_backend.go` (`pluginLifecycleBackend`) |
| **Cost summary** | Aggregates executor, group, and total costs locally. SDLC-table joins stay plugin-side. | `bridge_daemon_cost.go` | MCP `daemon` tool cost queries via `mcp.ProtocolCostsQuerier` |
| **MCP daemon dispatch** | Resolves and hydrates task dispatch and workflow start state for host MCP calls. | `bridge_daemon_dispatch_mcp.go` | `internal/pluginruntime/protocol_dispatch.go` and `protocol_workflow_start_state.go` |
| **Dispatch-consumer liveness** | Registration and heartbeat update the project's worker pulse. The response identifies the last pulser by worker ID and returns `found:false` when there is no pulse. A missing project root is invalid. Clean deregistration clears that worker's pulse immediately. Unregistered or rootless deregistration has no effect. | `bridge_daemon_worker.go` and `bridge_daemon_liveness.go` | MCP redispatch and public liveness reads via `mcp.ProtocolConsumerLiveness` |
| **Queue submission and administration** | Submission drives admission. Queue administration depends on capabilities supplied by the active daemon owner. | `bridge.go` and `bridge_docs.go` | MCP `daemon` tool actions via `mcp.ProtocolWorkerQuerier` for queue administration |

Local gate evaluation uses the separate `gates` component, wired by
`bridge_gate_handlers.go` and reached through the Orchestrator's gate router.

Queue administration and queue inspection are separate capabilities. The bundled
plugin exposes the persisted dispatch inventory through its public tasks tool;
see [worker queue inspection](../../sdlc-contract/docs/task-lifecycle.md#inspecting-the-worker-queue).
The host's missing-administration refusal may append the active daemon owner's
`config.queue_read_hint` verbatim. This metadata is presentation text, never a
command to parse or execute, and a superseded provider cannot supply the hint.
An absent hint leaves the generic capability refusal. Configured administration
continues through the existing protocol unchanged.

A loss report that cannot be recorded is classified, not collapsed.
`worker_lease_lost` returns `LOSS_REPORT_UNAVAILABLE`
(`core/plugin/daemonproto/lease_loss.go`) with neutral
`{phase, category, outcome}` facts for retryable store contention and deadline;
custody or session conflicts return `CONFLICT`/`FORBIDDEN`, a correlation miss
`NOT_FOUND`, and only an unclassifiable failure remains `INTERNAL`. The host
decodes the code through its daemonproto decoder, and the worker's loss-report
loop retries any non-nil refusal. The code is additive and transform-only
decoded: an unknown, absent or malformed code is passed through unchanged, so an
older provider, or a provider that does not share this vocabulary, never makes
the host refuse or drop a loss report.

The bundled plugin declines terminal workflow entries and late non-work entries whose default ordered continuation reaches a terminal before executor work. It uses the runner’s preferred terminal and first legal transition selection, rather than state-name spelling or YAML state declaration order. Declines name the incoming status and selected state, leave task status unchanged, and submit no lease; operators must move the task explicitly through its lifecycle before dispatching. The ordinary mapping also admits work entries and precursors that continue into work. This admission policy belongs to the bundled plugin’s `workflow_start_state` method; direct runner leases and other providers' implementations are separate surfaces.

For a fresh task-backed ad hoc run without a range or parked continuation,
a daemon advertising `daemon:adhoc-entry-v1` receives `adhoc_entry_version=1`
alongside `task_id` and `status` on `workflow_start_state`. Check the entry
against the expected post-claim status before reservation. Return the same
version, `process_name`, a declared nonterminal `start_state` and `source`
(`initial`, `status_match` or `provider_resume`). The host requires the echo.
Other calls retain the original wire shape.

When an alternative is available, return `WORKFLOW_START_DECLINED` with
`details.error_kind=workflow_start_declined`, `reason=entry_not_admitted`,
`entry_state`, `working_entry_state` and, for approved work, `approved_revision`
in the same details object. Use the provider's current verified artifact
revision. Without a safe alternative use `no_reachable_entry`. The host
surfaces the refusal before reserve. See [weft-local's approved design
path](independent-design-stage.md).

`unavailability_class` also appears in unavailable escalation metadata, using the
same canonical spelling as the audit record. Schema version remains 1; historical
records without the field are readable but do not prove unresolved inventory.
The worker resolves `on_unavailable: allow_if_unresolved` to pass only for unresolved
inventory and to escalate for declared evaluator failures. Existing reasons stay
unchanged; pass/fail/escalate remain reason-agnostic and omission means escalate.

A worker uses the workflow runner when the run carries a workflow, and the
shared flat runner with the ADR 0020 §6 roster otherwise. The scheduler captures
public frontier grants and submits them through `dispatch.Service`; it never
constructs a local runner. Worker audit acknowledgments precede retry or terminal
action, and one finalizer owns the terminal report. Missing or failed audit
acknowledgment returns `GateEvaluationRecoveryError` and preserves recovery.
WorkflowRunner uses its mandatory writer for every outcome; the flat runtime
records unavailable/ineligible errors and the aggregate attempted gate verdict.
An empty roster evaluates nothing and writes no verdict row. Aggregate verdicts
require acknowledgment before history/metrics, pass checkpoint, retry or disposition,
as specified by ADR 0012's aggregate-verdict amendment.
An error row precedes the existing single failure with unchanged reason. Audit
recovery preserves the last acknowledged task status and claim, workspace and
existing checkpoint. See the amendment in
[ADR 0012](../adr/0012-runner-runtime-unavailable-policy.md).

#### Escalation reader root and lifetime

MCP `worker action=escalations` and CLI `weft worker escalations` share one
pending-inbox projection. The bundled task actions provide a convenience view
over the same local records. For a local daemon owner the reader attaches lazily
to the fixed operator project root's `.weft/daemon.db`. A session started before
the first escalation can observe the worker's later write. Cold reads and
resolution of an absent record create no database, parent directory or sidecars.
Resolution returns `NOT_FOUND` for an absent record. Existing stores use the
normal WAL and migration initializer. Explicit interchange import can create the
store. Remote owners must serve the namespace-bound settlement read over the
pinned daemon transport. A remote failure never reads the local inbox.
See [daemon owner bindings](daemon-owner-bindings.md#selection-follows-the-owners-declarations).

A worker may rebind its escalation writer to a lease root that differs from its
boot root. If it writes under root B, inspect or resolve from a session rooted at
B. A reader rooted at A neither follows that rebind nor searches other roots;
sharing the SDLC `--db` does not change this scope. The recorded `worktree_path`
is for inspection, not reader discovery.

The task resolution action records an answer only. It does not reopen the task
or enqueue work. Daemon redispatch instead requires a pending escalation and
resolves it as part of redispatch; do not resolve first and then redispatch.

#### Workspace contract on escalation

Native stage failures preserve a machine reason and bounded explanation in the
escalation event (`reason`, `question`, `metadata.failure_message`) and in the
aborted run-state visit (`termination.reason`, `termination.message`). Optional
`message_truncated` evidence explicitly marks the 4096-byte UTF-8-safe message
bound. Legacy reason-only records remain readable. A configured resume is not
itself a resume error; only a typed adapter resume refusal gets
`SESSION_RESUME_UNAVAILABLE`. State preparation remains lease/CAS fenced and is
not evidence of confirmed provider delivery.

A failed or escalated managed terminal event can carry `result_reference` with
the branch head observed before submission. `result_validation` is
`observed-committed-head`, with `result_dirty` when applicable; this does not
populate the strict clean-result cache or authorize Complete/range hand-off.
Observation uses at most one second of the existing terminal drain deadline.
`result_observation_error` preserves lookup diagnostics alongside a headless
candidate when identity or Git validation fails. No lookup failure replaces the
original terminal explanation, and the observed ref can move after capture.

In WorkflowRunner, terminal gate-rejection escalations (human decisions, weak-engine decisions,
and budget exhaustion), unavailable-gate escalations, and state-handler
escalations preserve the workspace, including when a remote worker dehydrates
it first. The escalation's `worktree_path` identifies the directory for human
inspection and resume tooling; local redispatch does not read this path and
instead provisions a fresh workspace. On the `persistent_project` shape the
preserved directory is that lease's managed worktree, never the live checkout;
both worktree prune triggers retain it while the escalation is unresolved
([worker-lease-lifecycle.md § Startup and periodic prune](worker-lease-lifecycle.md#7-startup-and-periodic-prune)).
On the ephemeral sandbox shape, the preserved directory is the operator's to
remove after inspection or recovery, just as for unavailable-gate escalations. Successful workflows still invoke
their provisioner's normal cleanup.

**The resumed run re-enters at `escalated`, then walks into `in_progress` and
re-runs the gates that rejected it.** `redispatch` sets the resumed workflow's
`StartState` from the escalation's `workflow_state` metadata, which records the
*escalation* state (`escalated`), not the failing work state. `escalated`'s only
outgoing edge is `in_progress` (`sdlc-contract/workflows/software-engineering.yaml`),
so that is the only legal re-entry, and the resumed attempt must re-earn
`in_progress → verified` — which carries the `verification`, `acceptance_check`
and `code_review` bindings. This is intended, not incidental: re-entering at the
failing work state instead would let a resumed run begin on the far side of the
gate that rejected it, bypassing precisely the check the escalation was raised
about. Re-running the gates is the point of resuming at all. The new attempt is
also a structurally separate audit unit — `redispatch` opens a fresh work session
rather than inheriting the prior attempt's.

#### `cancel` is a cascade, and `force` is not a control on it

`cancel` and `requeue` look symmetric on the wire — both take `{task_id, force}` —
but they are not, and the asymmetry is deliberate:

- **`requeue` honours `force`** and threads it through unchanged.
- **`cancel` is always a cascade.** Terminating a leased task is the queue
  admin's job, so a cancel force-cancels regardless of what the caller asks.

Because `force` cannot change a cancel's outcome, the wire **refuses
`force: false`** with `INVALID_PARAMS` rather than accepting it and
force-cancelling anyway. Accepting it was a false assurance with a destructive
outcome: a caller could ask to spare a leased task, receive
`{"status":"cancelled"}`, and have a running execution terminated.

`force` absent and `force: true` are both accepted — `true` is redundant but
consistent with what cancel does, and the host's `QueueAdmin.CancelTask` sends
it. Note the host interface takes **no** force argument, so no first-party
caller can express `false`.

Deleting the field instead would not have closed this: `encoding/json` ignores
unknown fields, so `force: false` would still have been accepted and still have
force-cancelled. **The refusal is what makes the contract honest** — an ignored
parameter and a silently-dropped one are the same defect.

### Retained ad hoc fixes

The pinned daemon owner advertises `daemon:adhoc-fix-v1` alongside
`daemon:adhoc-claim-v1`. The optional `task_adhoc_fix_position` read binds
a completed task lifetime, the historical delivery, active process and approved
input to the proposed entry. A signed v2 reserve carries `fix_precondition`
with this snapshot, the terminal operation ID and a feedback digest. The owner
must revalidate the snapshot, record the reopen with the reserve actor and
reason, and claim in one transaction. Success requires a performed claim and
`fix_ack` v1 with the status history ID bound by the receipt's request digest.
A stale snapshot refuses the reserve. A lost response follows normal inspection
and settlement.

weft-local implements this contract. Other owners must implement the read,
reserve and receipt semantics before declaring support. A missing capability
or method gives `FIX_PROVIDER_UNSUPPORTED`. Upgrade the active owner and
restart the daemon. The host never substitutes a different store or an
ordinary redispatch.

### Workflow start-state read failures

`core/plugin/daemonproto` publishes `WorkflowStartUnavailableError` and
`WorkflowStartTaskNotFoundError`, with `EncodeWorkflowStartStateError` and
`DecodeWorkflowStartStateError`. The stable unavailable pair is
`WORKFLOW_START_UNAVAILABLE` / `workflow_start_unavailable`; the missing-task
pair is `NOT_FOUND` / `workflow_start_task_not_found`. Kinds use the existing
`details.error_kind` key. The encoder serializes the public Message, never the
private Err cause. The decoder preserves the incoming routed cause and accepts
only matching code/kind pairs. Bare legacy NOT_FOUND, malformed pairs and unknown
errors retain their original failure semantics.

`dispatch.ClassifyWorkflowStartStateError` is the single host outcome owner.
`Service.ApplyPluginStartState` retries only explicit provider unavailability:
three resolver calls at most, with two exponential waits based on 100 ms and
up to 50% positive jitter. All attempts retain the same request and preparation
context/deadline. Cancellation stops the campaign; an insufficient remaining
deadline stops before the next wait. No session, reopen, upload or queue submission
is repeated by this loop. Exhaustion remains an unavailable error; task-not-found
returns the named public error immediately. Unknown errors fail closed with their
diagnostic and wrapped cause. Existing state/process agreement checks still apply
before accepting a recovered answer. Retry logs contain operation metadata and
attempts, without provider diagnostics or request payloads.

Weft-local emits the missing-task pair when the requested task is absent.
It emits the unavailable pair for operational task or project read failures
and temporary workflow I/O errors. A missing project still selects the default
process. Invalid definitions and unknown workflow names still decline with
`workflow_unresolved`. Temporary load errors are excluded from the definition
cache so the next attempt can reload the workflow. A bare legacy `NOT_FOUND`
remains unclassified and fails closed without retry.
Old hosts fail closed on the additive kinds without retry; new hosts retain
old-provider behavior for unclassified errors.

This read policy does not extend `lifecycle_workflow_state`. The host sends state
entry through the scheduler lifecycle command and decodes REPORT_UNAVAILABLE /
REPORT_REFUSED with `DecodeProgressReportError`. REPORT_UNAVAILABLE means an
uncertain write acknowledgment, not permission to resend an edge traversal.
Both outcomes retain the existing stop/finalization contract described below;
automatically retrying these writes could repeat a committed lifecycle effect.

### Declaration ownership

Each wire declaration has one owner. Provider-facing dispatch receipts, ad hoc
coordination, lifecycle/workflow payloads, range positions, artifact negotiation
and scheduler acquisition effects, run negotiation, guarded enqueue envelopes,
redispatch wire declarations, and the worker lease, renew/decline, lease-loss,
run-state and terminal-report codecs with their execution binding live in
`core/plugin/daemonproto`, beside the shared transport. A separate-module
provider can import these DTOs and their strict decoders directly. Transport
framing and preserved original error-envelope evidence stay in
`core/plugin/transport`.

The host's `internal/daemon/daemonproto` retains explicit queue/frontier adapters,
worker registration, heartbeat, listing, progress, gate-evaluation and bound
workflow-state envelopes, saved-grant run binding resolution, and credentials. Guarded acceptance effects and queue
authority stay with their existing owners; the shared codecs validate wire shape
and identity without granting authority.
Public scheduler decoders pass their pure semantic extension explicitly;
strict syntax and required presence are checked before that extension. The public
`WorkItem` and `FrontierWindow` records preserve their existing JSON shapes.
Host queue values cross this boundary through explicit adapters in both directions;
the Queue interface, WorkLease authority, sentinels and runtime behavior remain
internal. A record conversion grants no execution authority. The separate queue
migration consumes this same public wire contract rather than creating a mirror.
The bound worker workflow-state payload composes public traversal fields with the internal
execution binding, preserving the flat wire shape.

Public literal/key pins run in core; host pins cover retained contracts and mixed
worker envelopes. A pin failure is a protocol change requiring a versioning
decision. `lint-daemon-method-consts` derives each owner's vocabulary from source
and detects duplicate blocks across the boundary as well as in other packages.
No compatibility alias or mirrored declaration connects the two packages.

Exception (tracked as a follow-up): the names published to core by the
guarded-enqueue publication are temporarily aliased or delegated in the host
package; no other alias or copied codec is permitted. The retired method constants
and request types are also temporarily re-exported in `internal/daemon/dispatch_payload.go`.
`TestDaemonprotoPublicationBoundary` pins the allowed names in each source file.

Published names: `MethodRunContract`, `RunContractVersion`, `WorkerRunContractVersion`,
`RunContractResult`, `PoolAdmissionDedupContract`, `DecodeRunContractResult`,
`MethodEnqueue`, `EnqueueParams`, `EnqueueResult`, `EnqueueAdmissionFacts`,
`DecodeEnqueueParams`, `DecodeEnqueueResult`, `DecodeEnqueueResultForNamespace`,
`DecodeEnqueueAdmissionFacts`, `DecodeGuardedEnqueueParams`, `DecodeGuardedEnqueueResult`,
`DecodeParams`, `DecodeDaemonResponse`, `ExecutionRefusal`, `ValidatePoolExecutionContract`,
`SupportedWorkerRunContract`, `WorkerBindingContractVersion`, `ValidateWorkerRunFrame`,
`ValidateWorkerRunJSON`, `CodeInternal`, `ErrorKindMalformedLease`, `ErrorKindNilDaemonResponse`,
`RedispatchClaimant`, `MethodTaskReopenForRedispatch`, `MethodTaskRestoreEscalated`,
`TaskReopenForRedispatchParams`, `TaskRestoreEscalatedParams`, `DecodeRetiredDispatchParams`
and `RetiredDispatchMutation`.

`core/plugin/daemonproto/conformancetest` publishes provider cases and canonical
JSON golden vectors. The core module's tests execute an independent provider
module offline against a temporary standalone core copy, so workspace dependency
resolution cannot hide a missing public surface. Real providers run those same
cases; guarded enqueue providers follow the
[exported-codec acceptance cases](../../core/plugin/daemonproto/conformancetest/guarded-enqueue.md).
These cases cover the full enqueue acknowledgment, beyond receipt-only callbacks.
Scheduler providers also run `RunScheduler` for captured effects and
conditional rollback. Host binding, event fan-in, queue transaction and credential
policies retain host tests.

### Pool run contract and admission journal

Pool admission and acquisition negotiate **run_contract v1** together. The
authoritative declaration, request/result types and operation-specific decoders
are in [`daemonproto/run_contract.go`](../../core/plugin/daemonproto/run_contract.go);
the immutable admission and grant facts are documented in
[`core/executor/run_admission.go`](../../core/executor/run_admission.go). Consult
those owners for literal versions and JSON keys rather than maintaining another
wire shape here.

Dispatch checks provider support before creating or reopening a work session.
The provider decodes enqueue admission before storage effects and checks a
worker's contract version before allocating a grant. Missing, old or unsupported
contracts refuse at those boundaries; there is no compatibility path that mints
identity from task correlation or treats a generation as an attempt. Both CLI
worker backends, MCP enqueue, the plugin helpers and the stdio bridge carry the
same facts through the shared decoders. The private grant binding contains bearer
references; public dispatch outcomes expose admission identity and dispatch time
without those references.

The host owns the durable admission journal in `daemon.db`, separately from the
provider's queue. [`admissionstore/db.go`](../../internal/daemon/dispatch/admissionstore/db.go)
owns its tables and independent schema marker; plugin schema versions do not
version this store. [`admissionstore/store.go`](../../internal/daemon/dispatch/admissionstore/store.go)
serializes lookup and mint, preserves the immutable input snapshot and rejects a
conflicting reuse of a scoped producer key. An omitted producer key is generated
and returned to the caller. Queue-side deduplication independently checks the
provider admission and prevents a second row for its immutable key.

The journal stamps the first submission request's time once. Preparation replay
reuses the original run; intentional redispatch uses a new admission and records
the authoritative predecessor. The durable submission journal records invocation
intents and accepted/rejected/unknown evidence separately from admission identity.
Acceptance wins aggregation; pending or unknown invocations prevent rejection
compensation. See [dispatch submission journal](dispatch-submission-journal.md)
for replay authorization, namespace pinning, cleanup and operator recovery.

Saved-checkpoint recovery uses the read-only exact-grant resolver before worker
capture and bootstrap renewal. A missing or mismatched identity refuses startup
while retaining evidence; a successful lookup allocates no grant or attempt.
See [worker lease lifecycle](worker-lease-lifecycle.md#10-operator-procedures) for
the coordinated host/provider upgrade and legacy-row inspection policy. Upgrade
both sides before restarting workers: historical rows retain NULL identity and
refuse acquisition, renewal and rebind with a row-specific new-dispatch remedy.

#### Guarded lifecycle receipt contract

Managed pool enqueue and redispatch also require
`dispatch_lifecycle_contract({"version":1})`. The result declares version 2,
`contract="dispatch-lifecycle-receipts-v1"`, the same `provider_namespace` as
`run_contract.dedup_namespace_id`, `acceptance="atomic-enqueue-v1"`,
`session_ownership="exclusive-reservation-v1"`, `retention="authority-lifetime"`
the complete method roster below and `guarded_dispatch_modes`, a required,
non-empty array of unique `poll` or `push` values. The probe and lifecycle
receipt versions stay at 1. Weft-local advertises `["poll"]`.

A missing method or mismatched capability
refuses before preparation with `provider_lifecycle_receipts_required`; an affected
retained occurrence names `weft dispatch-recovery inspect|begin|complete`.

A provider that advertises the contract but cannot answer a preflight probe for a
transient, credential, namespace or attestation reason returns a typed refusal
instead. The host renders only the bounded fields below and never copies provider
message text or raw error text into the dispatch error:

- `run_contract` unavailability uses a `ProtocolError` with
  `details.error_kind="run_contract_unavailable"`, a bounded lower-case
  `details.step` label (for example `run_contract dedup namespace`) and
  `details.cause_class` from the closed set `auth`, `network`, `namespace`,
  `state`, `census`, `attestation`, `config`.
- `dispatch_lifecycle_contract` attestation refusal uses a `ProtocolError` with
  `details.error_kind="dispatch_lifecycle_attestation_refused"`, a
  `details.reason` from the closed dispatch-enablement admission set
  `provider_not_ready`, `build_unstamped`, `census_record_missing`,
  `census_record_unreadable`, `census_record_malformed`,
  `census_service_set_stale`, `census_failed`, `census_foreign_commit`,
  `census_foreign_revision`, or the explicit census binding mismatch spellings
  `census_binding_mismatch`, `census_mismatch`,
  `attestation_census_mismatch`, and an optional bounded `details.step` label
  such as `dispatch_lifecycle_contract`. The same closed reason may be carried
  under `details.reason` on a `provider_lifecycle_receipts_required` error or
  after the fixed `dispatch lifecycle not enabled: ` prefix.
- A provider with no daemon component or whose `run_contract` method is
  `METHOD_NOT_SUPPORTED` without a typed refusal still renders
  `provider <name> requires provider_lifecycle_receipts_required (...);
  upgrade/restart before retrying`. Unknown or untyped errors fail closed to
  that capability diagnostic with no provider text.

Fresh `--target remote` dispatch and its `cloud` alias require advertised
`push`. Fresh redispatch of a retained tarball also requires `push`.
If the provider omits `push`, the host refuses before creating a task,
preparation intent, reservation or upload. The refusal uses `INVALID_PARAMS`
with `error_kind=dispatch_mode_unsupported`, `rule=dispatch_mode` and
`submission_outcome=not_submitted`. It names the provider, requested mode and
advertised modes. Retained replay and recovery use their recorded identities.

During the coordinated provider rollout, the host accepts the exact v1 result
shape for poll and retained operations. V1 provides no mode advertisement, so
fresh push receives the same early refusal. An old host rejects a v2 result.
Upgrade compatible peers together and restore compatible peers on rollback.
The follow-up is “Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2”.

| Method | Request authority and result |
| --- | --- |
| `work_session_reserve` | `version`, `preparation_id`, `expected_provider_namespace`, `begin` (task/root/agent/source/release/metadata). Returns the original preparation/namespace/session/ownership token/state on exact replay. |
| `work_session_release` | Version, preparation/session/ownership token and expected namespace. Conditionally closes an unpublished reservation and returns its retained released tombstone. |
| `dispatch_lifecycle_open` | Version, full binding, canonical positive decimal-string generation, claim ID, ownership token and expected namespace. Returns the same binding, namespace and current generation/claim/private-token handle. |
| `dispatch_lifecycle_read` | Version, binding, handle and expected namespace. Returns a coherent binding/handle/namespace/phase/receipts snapshot. Empty receipts is an explicit array. |
| `dispatch_lifecycle_apply` | Version, binding, handle, immutable effect ID, command digest, command and expected namespace. Returns the exact durable receipt. Commands are reopen/restore (actor and reason), seal_rejected, or abandon. Acceptance is produced only by guarded enqueue. |

The authoritative wire types/decoders are
[`dispatch_lifecycle.go`](../../core/plugin/daemonproto/dispatch_lifecycle.go)
and its operation-specific decoder/validator files. Binding has explicit
`authority_id`, `scope`, `admission_key`, `provider_admission_key`, `run_id`,
`input_digest`, `task_id`, `escalation_id`, `session_id`, `preparation_id` and
`repo_root`. An empty escalation ID remains explicit for initial enqueue. A handle
contains `generation`, `claim_id`, `token`; both handle and ownership tokens are
private bearer authority, never diagnostics.

Guarded `enqueue` carries `lifecycle_binding`, `lifecycle_handle`,
`acceptance_effect_id`, `request_digest`, `session_ownership_token`, frozen
`request`, executor inventory and `expected_dedup_namespace_id`. Request/command
digests come from daemonproto's canonical digest helpers. Acceptance, queue insert
and session transfer share the existing queue transaction, including its final
request-deadline check for new admissions. Matching acceptance replay precedes
mutable admission checks/deadline, while the current fence remains mandatory.

Reservation states are reserved -> bound -> transferred or abandoned, and
reserved -> released. Reserved/released results omit run/abandon fields;
bound/transferred include run_id; abandoned includes run_id and abandon_effect_id.
Abandon receipts contain exact session_closure identity and active -> abandoned
status. Phases are open -> accepted or open -> rejecting -> rejected. A terminal
open can advance read/replay fencing but cannot revive ownership or replace a
newer candidate with its predecessor. Immutable receipts retain original
applied_generation and acknowledged_at; newer handles never rewrite them.

All lifecycle payloads decode through their operation-specific daemonproto decoder
at both ends, including echoed binding/namespace/handle and receipt unions. Missing,
null, duplicate, unknown, aliased/case-folded keys, invalid UTF-8, trailing JSON,
noncanonical/overflow generations and wrong digests refuse before effects.
`dispatch_lifecycle_fenced`, `session_ownership_mismatch`, `session_reserved` and
namespace/conflict refusals are typed; a generic CONFLICT proves no queue outcome.

A guarded `enqueue` can refuse by returning a `ProtocolError` with code
`CONFLICT` and `details` of type `DispatchAdmissionPolicyRefusal`. Its
`error_kind` is `dispatch_admission_policy_refused`. The closed `reason` set is
`task_missing`, `task_state_unavailable` and `task_hold_conflict`. Its `binding`
echoes the full lifecycle binding listed above. `generation` and `claim_id`
echo the current handle, and `acceptance_effect_id` and `request_digest` echo the
guarded request. The details contain no tokens.

The host requires a match against the current invocation and validated evidence
from the original error envelope before treating the submission as rejected.
Core transport retains bounded private original bytes through ingress validation
so duplicate keys and invalid UTF-8 are detected before details normalize into
maps. Sanitizing copies preserve validated evidence, and authority mutation
invalidates it. The host renders the closed reason with its own message and next
step on the CLI and in the MCP result. Provider text and binding details stay
private.

#### Optional dispatch refusal read

`dispatch_refusal_read_v1` is a read-only lookup on the original daemon or
named placement component. Ordinary submission does not require it. Use
`DecodeDispatchRefusalReadParams` on ingress and
`DecodeDispatchRefusalReadResult` against the exact sent parameters on return.
Match the authenticated tenant, namespace, provider key, placement, run and
canonical request digest against retained admission history. Pool additionally
binds the lifecycle binding and acceptance effect ID. Named placement uses
the digest of the inner enqueue request.

Echo the identity. Return the decision (`accepted`, `unknown` or `refused`),
`final_for_occurrence`, and separate `session` and `lease` states (`active`,
`inactive` or `unknown`). A refusal requires a stable SHA-256 decision digest.
Only a durable veto covering **all** deliveries can certify final refusal.
The provider must exclude any past acceptance and prevent later acceptance,
session activation or grants even for delayed requests. Report inactivity
only from a coherent read of the owning reservation and lease authorities.
An outstanding reservation counts as active. Return unknown when the record
cannot establish these facts. Never create a veto on read or infer one from
queue absence, current policy or a single invocation error.

#### Optional pool options resolution

A daemon component may advertise `daemon:resolve-pool-options-v1` to serve
`resolve_pool_options`. The exchange is read-only. Only the provider interprets
option names. The declaration leaves the existing contract probes unchanged.

Decode the request with `DecodeResolvePoolOptionsParams`. It requires version 1,
mode `poll` or `push` and a `provider_options` string object (empty is valid).
Retain an immutable request snapshot for `DecodeResolvePoolOptionsResult`.
The result carries version 1 and the complete `provider_options` object.
Every original key and value must survive exactly, including empty values.
Both maps reject folded aliases and permit up to 64 nonempty keys of 128
bytes each, values of 16 KiB each and 64 KiB per raw and re-encoded object.

For a refusal, select a closed reason via `EncodeResolvePoolOptionsRefusal`.
Never forward parser errors, options or provider prose. Use
`DecodeResolvePoolOptionsRefusal` after strict error-envelope validation.
A failed call or invalid reply supplies no usable defaults.
Providers can run `conformancetest.RunResolvePoolOptionsWire` independently.

#### Optional pool admission preflight

The selected daemon component can advertise `daemon:pool-admission-check` in its
manifest capabilities to enable the read-only `pool_admission_check` method.

| Optional method | Capability | Request | Reply |
| --- | --- | --- | --- |
| `pool_admission_check` | `daemon:pool-admission-check` | `PoolAdmissionCheckParams` | `PoolAdmissionCheckResult` |

The request contains `version: 1`,
`placement: "pool"`, `task_id`, `admission_key` and
`expected_provider_namespace`. The `PoolAdmissionCheckResult` echoes those
fields and sets `may_begin`. A refusal sets `may_begin: false` and supplies a
`reason` from the closed set above. An eligible result sets `may_begin: true`
and omits `reason`. The check runs for fresh pool
enqueue after admission replay lookup and before preparation intent, reserve
and upload. A valid refusal uses the same host diagnostic and creates no
preparation or lifecycle effects. A failed call or malformed or mismatched
reply stops preparation with a safe lifecycle diagnostic. Guarded enqueue
continues to decide final admission atomically. Unadvertised providers use the
existing path.

Before any lifecycle call, private diagnostics replace inherited progress callbacks
and latch privacy on the selected stdio instance. Raw progress, late/orphan frames
and stderr are suppressed before callback/fallback/log/ring retention; replacements
inherit privacy before startup. Safe host-owned notices and typed error classifiers
remain. Bearers must not appear through wrapped errors or inspection.

Legacy managed `work_session_begin` and tokenless enqueue aliases refuse. Retired
`task_reopen_for_redispatch` and `task_restore_escalated` strictly decode then return
METHOD_NOT_SUPPORTED / provider_lifecycle_receipts_required with replacement_method
`dispatch_lifecycle_apply`, without TaskService effects. Ordinary manual/worker
session operations retain their separate contracts; they cannot mutate protected
preliminary ownership. Upgrade compatible host/core/provider versions and restart
writers together; alternate providers must implement the complete atomicity,
fencing, ownership, retention and strict-error contract before affected submissions
are enabled. See [dispatch submission journal](dispatch-submission-journal.md) for
reconciliation, lifetime growth and the remaining operator recovery path.

#### Operation-specific decoders at every ingress

`daemonproto` also owns one decoder per worker operation
([`worker_decode.go`](../../internal/daemon/daemonproto/worker_decode.go)): a
`DecodeWorker*Params` for each request, which requires that operation's
identifiers (a worker id, a lease token, a lease reference) and refuses a missing
one with `INVALID_PARAMS`, plus `DecodeWorkerLease` for the lease result and
`DecodeDaemonResponse` ([`codec.go`](../../internal/daemon/daemonproto/codec.go))
for any routed response (re-exported from
`core/plugin/daemonproto/codec.go`). Both ends use them: the plugin's registered worker
handlers (`pluginserver/bridge_daemon_worker.go` and
`bridge_daemon_worker_binding.go`) decode before any backend effect, and the host
decodes at its ingresses (`internal/cli/daemon_worker_plugin_backend.go`,
`internal/cli/tasks_watch.go`, `newDaemonInvoke` in `internal/app/app_executors.go`).
Add a new ingress through these decoders; never `json.Unmarshal` a worker payload
by hand.

- **A partial lease is refused.** A lease result with a token and no task id, or a
  task id and no token, is a typed `malformed_lease` error. The worker refuses it
  before acknowledging or launching an executor.
- **An empty or `null` lease result still means no work.** Older peers encode
  "nothing to lease" that way, so the decoder preserves it.
- **A nil `*transport.Response` is a typed error** (`nil_daemon_response`), never a
  nil result read as success.

**Why.** Each side used to decode its own way. A request missing its identifier
reached the backend and acted on an empty value; a partial lease reached the
worker loop; a nil response could read as an empty success. One decoder per
operation, used at both ends, makes the contract the same on either side of the
wire. The characterization and decoder tests are
`internal/daemon/daemonproto/worker_characterization_test.go` and
`worker_decode_test.go`.

The larger neutral payload contracts the host and plugin both decode live in
`internal/daemon/scheduler_payload.go` and
`internal/daemon/dispatch_payload.go` (also imported by both processes).
`work_session_begin` serves ordinary manual and worker sessions. Its response
includes `session_id` and an optional boolean `resumed`. Explicit `false` means
the call created the session. `true` means it reused the session. An omitted
field carries unknown provenance and receives the same cleanup protection as
`true`. Managed pool preparation uses the exclusive reserve/open path above.
On failure the provider can close only the attempt's unpublished reservation
through its fenced release.

The local tasks tool exposes persisted worker/scheduler gate records with
`tasks list_gate_evaluations --task-id <id>`. CLI and MCP use the same plugin
handler. It returns full recorded verdict/provenance fields and the durable
`logged_at` receipt time, with distinct `empty` and `recording_unavailable`
results. See the served `task-lifecycle` topic for pagination and error semantics.

### Execution evidence on worker completion

`worker_complete.result` can include `completion_evidence` and `no_change`.
The v1 evidence object identifies the run, execution, opaque lease generation,
engine and 1–32 invocation observations. A present invocation requires a
successful-completion count, including an explicit zero. The host derives grant
correlation from the admitted binding and preserves the generation string.
The provider resolves authorization scope from the grant. Operator
registration and credential mint retain their operator scope contract.

`worker_register.identity` can advertise `completion_evidence_versions` by
engine. The strict daemon decoders accept the fields after upgrade and accept
their omission. Deploy the upgraded receiver and an adapter that preserves the
fields before the sender. The admission `run_contract` version remains 1.

A correlated Complete error can carry structured provider refusal or replay
evidence. The provider adapter can encode a proven no-write response with
`EncodeWorkerCompleteRefusal` using `evidence_required`, `invalid_evidence`,
`execution_failed`, `result_required`, or a bounded provider reason (non-empty,
at most 256 bytes of valid UTF-8 with no control characters).
`EncodeWorkerCompleteRetry` carries replay permission and distinguishes proved
non-delivery from an uncertain write. The host only interprets a correlated
completion reply from the bound daemon transport. A verified no-write refusal
produces an unsubmitted outcome and one out-of-band operator escalation.

### Completion summaries

The `worker_complete` result carries optional
[`CompletionSummary`](../../core/executor/completion_summary.go) metadata. The local
scheduler adapter formats that metadata once, for both status history and the
completion event. Missing counts are omitted; a measured zero is printed as zero.
An absent disposition is omitted, including the label.

Fresh managed workflow Complete payloads also carry optional
`workspace_result_ref` with `repository_common_dir`, `branch`, `base_commit` and
`head_commit`. Branch is a full `refs/heads/weft/lease/<id>` name; commits are full
object IDs. Base is pinned at allocation and head is the clean committed snapshot
before terminal readiness; their meanings remain stable for consumers comparing
changes relative to run start. The existing RunResult decoder transports the ref,
and the local scheduler includes all four fields in durable status history and
as a structured object in the completion event. No lease bearer token is included.
The ref survives tree cleanup because Git retains the named branch. It represents
local delivery, with no automatic merge or remote push. Missing/unreachable
results stop before Complete and retain recovery material. Out-of-tree providers
must adopt the optional field to persist or project this contract; legacy modes
and checkpoint-only completion have no newly inferred result. Gate evidence
requirements are a separate consumer contract.

Workflow summaries count acknowledged gate-audit rows in the current invocation,
including unavailable and error outcomes. Gate transport retries without a row do
not count. A revision is an additional engine execution caused by a rejected gate,
including a return from an auto gate to a work state. Workflow disposition is
omitted, and verdict metrics and omega inputs remain unchanged.

The `(this run)` suffix distinguishes these counts from the lifetime history
returned by `tasks list_gate_evaluations`. They agree with the full history for a
new task; on redispatch compare the before/after audit delta. Checkpoint recovery
cannot reconstruct these counters and reports
`completed (this run; counts unavailable)` instead of inferring counts from its
passed-gate set. RunnerRuntime retains its existing verdict-round counts and
verdict disposition. The carrier is additive; host and bundled plugin must ship
together. Out-of-tree consumers must adopt it separately; legacy workflow
metrics remain unpopulated.

## Why three keying models (the non-obvious part)

The worker surface is **lease-token** keyed (a worker leases an opaque token,
reports against it). The scheduler frontier negotiates
`scheduler_lifecycle_contract` (`scheduler-acquisition-effects-v1`) before granting
work. Its versioned grant carries the complete token/generation acquisition and
provider namespace. `scheduler_lifecycle_apply` supplies a closed command union
for progress, workflow entry, gate audit, session attachment and composite terminal
effects. `scheduler_lease_lost`, Nack and Extend retain the same full capture.
Operation-specific `daemonproto` decoders run before provider effects and at host
ingress, through the existing `core/plugin/transport` framing. Responses bind the
exact acquisition, effect ID, command digest and receipt kind. Bound fencing
errors are token-free and require validated original-response evidence plus
matching acquisition echoes before the host classifies them as typed lease loss.

The old acquisition-less `task_complete`, `task_fail`, `task_pause`,
`task_log_progress`, `task_create_escalation`, `lifecycle_workflow_state` and
`scheduler_gate_evaluation` mutations fail closed. They cannot supply authority by
choosing an API or actor label. Public task APIs keep their existing payloads and
work for legitimate interactive owners after safe scheduler release. Task-ID
`task_release_claim` is provider recovery: it defers live scheduler ownership,
checks expired persisted ownership under the shared writer and never releases a
replacement/interactive owner. Manual session APIs remain separate from the
scheduler's guarded session attachment and terminal closure.

See [scheduler acquisition effects](dispatch-submission-journal.md#scheduler-acquisition-effects)
for transactional admission, replay and compatibility rules.

## Invariants

- **All lifecycle routes through the gate-enforcing `service.TaskService`,
  never raw `storage.update_lifecycle`.** Raw storage bypasses owner validation,
  status/work-log updates, agent counters, transition/gate checks, and
  escalation composition — it is rejected in review as an architectural
  violation. The admitted scheduler command supplies TaskService callbacks to the shared
  provider writer; retired task-ID daemon mutators perform no effect.
- **Preconditions fail CLOSED.** `scheduler_evaluate_transition` reloads the
  canonical task from the plugin store and denies (`allow:false`) on any
  unmet precondition; a *business* denial is `allow:false`, not a protocol error.
- **Idempotency + lease expiry.** `worker_complete`/`worker_fail`/`*_ack` are
  idempotent under re-delivery. A running lease is kept alive only by
  `worker_renew`; an unrenewed lease expires and requeues, and every write is
  fenced by the lease generation, so a worker that lost its lease cannot write
  over its successor: [worker-lease-lifecycle.md](worker-lease-lifecycle.md).
- **Worker identity is repo-scoped.** `worker_register` publishes one immutable
  binding of the registered `worker_id` and the `project_root` from
  `core/worker.ProjectRootLabel`, so a worker leases only its repo's tasks. A
  registration that changes either while leases are held is refused:
  [worker-lease-lifecycle.md § Registration binding](worker-lease-lifecycle.md#registration-binding).
- **Redispatch is refused unless a task-queue consumer is live.** A redispatch
  reopens the task and SUBMITS it to the task queue, and only a WORKER daemon
  drains that queue — the scheduler never adopts a redispatch claim (see
  `plugins/weft-local/pluginserver/bridge_daemon_scheduler.go` and the
  `i_scheduler_skips_redispatched` capstone arm). So before any state change the
  host asks the active daemon component `worker_liveness` (request
  `{project_root}`, result `{project_root, worker_id, last_seen, found}`) and refuses when
  no worker pulse is recorded: a never-seen project, a pulse older than 10m (2x
  the default 5m task-queue lease; `consumerliveness.DefaultStaleAfter`), an invoke
  error, or no wired client. The pulse is cleared PROMPTLY by a clean shutdown —
  `worker_deregister`, sent by the host worker's `pluginWorkerBackend.Close`
  exactly at "drain complete" (after the heartbeat goroutine has stopped and been
  waited for) and keyed by `(project_root, worker_id)` so it cannot erase a
  successor's pulse — so a stopped worker stops counting as a consumer at once.
  The 10m threshold remains the backstop for a CRASH, which cannot run shutdown
  code; the two paths are complementary, not alternatives. There is NO capability exemption: a daemon provider
  that does not serve `worker_liveness` answers with a `METHOD_NOT_SUPPORTED`-style
  error, and that error REFUSES every redispatch (as do a read error, a
  never-seen project, and a stale pulse). The refusal names the missing consumer,
  the project root, and the DAEMON PROVIDER (`componentRouter.DaemonProviderName`,
  rendered `none configured` when nothing provides the daemon component), so an
  operator can tell "this provider cannot answer" from "your worker is stopped".
  A daemon restart latch is the exception to the generic wording: it is returned
  as itself, with the restart remedy
  ([daemon-owner-bindings.md](daemon-owner-bindings.md#pinned-bindings-and-the-restart-latch)).
  `handleRedispatch` runs it before the dispatch work session begins (so a
  refusal records no abandoned session) and therefore before `submitRedispatch`
  issues `task_reopen_for_redispatch`, so a refused redispatch leaves the task
  exactly as it was (still escalated). The bias is deliberately conservative: a false
  refusal is a visible, recoverable error, while treating an absent consumer as
  live STRANDS the task `in_progress` under the `daemon:redispatch` sentinel
  forever — the defect this guard exists to prevent.
- **The public pulse read uses the redispatch evaluator.** `weft worker liveness`
  and MCP `worker action=liveness` return the same report for the resolved project.
  Both use `consumerliveness.Policy`, whose default window is 10 minutes.
  The states are `live` for a pulse within the window (including the exact
  threshold), `stale` for an older pulse, `absent` when the provider found no
  pulse, and `unavailable` when the provider could not answer. Only `live` has
  `dispatch_admitted=true`. The CLI prints the report for all four states and
  exits 5 for `unavailable`. A provider binding change returns a restart error.
  For process identities, use `weft worker list` or MCP `worker action=list`
  (the default `view=roster`). A recently crashed consumer can still have a live pulse
  until the window closes or a clean deregistration clears it.
- **Redispatch adoption is refused before registration (fail-closed attribution).**
  A task reopened by `daemon redispatch` is claimed by the shared
  `daemon:redispatch` sentinel, and the worker that leases it adopts that claim under
  its own identity when it takes the completion lock (`daemon_lock`,
  `AdoptRedispatchClaim` in `bridge_daemon_lock.go`), before any executor effect,
  so the resumed run's ownership-gated writes (the
  `worker_gate_evaluation` audit among them) can be attributed. Adoption is an act of
  attribution, so it may not run under the placeholder identity the bridge boots
  with: until `worker_register` has supplied a real `worker_id`, `worker_lease`
  REFUSES a sentinel-claimed task with `NOT_REGISTERED`. The grant it would have
  delivered is compensated at once with `DeclineLease`, which expires exactly that
  generation and consumes no attempt, budget or failure audit; if the decline itself
  fails, the refusal says so (`worker_grant_compensation_failed`). The host maps the
  code to `executor.ErrNotRegistered`, which the worker loop answers by
  re-registering, and the re-leased run adopts under the registered identity. Ordinary
  (unclaimed) tasks are unaffected: the first-run path establishes ownership through
  the normal claim flow and never needs adoption.
- **Bridges consume behavior capabilities, not raw storage handles.** The
  pluginserver daemon bridges (worker, cost, lifecycle, gates) obtain their
  leaser, cost aggregator, escalation root, and gate-registry root from the
  plugin-owned `weftlocal.DaemonCapabilities` surface — never a `*sql.DB` or the
  plugin's project root reached through a public accessor. The capability
  factories resolve the underlying SQLite handle internally through the plugin's
  single store resolver, so a non-SQLite backend can satisfy the surface (or
  fail closed with a clear `STORAGE_INIT_FAILED`) and the single-SQLite-opener
  invariant (exactly one opener of the DB file — no schema-version-mismatch
  class of bug) holds without exposing storage internals across the package
  boundary.

## Timeout budget (the worker stdio hop chain)

Every daemon request crosses the host's stdio recovery layer. Its per-request
envelope is derived per plugin by `internal/plugin.RecoveryRequestTimeout` from
that plugin's declared tool timeouts: the largest declared tool timeout plus a
fixed grace margin, floored at the host default in
`internal/plugin.DefaultRecoveryConfig` (wired at
`internal/plugin/manager_load.go`). A plugin that declares no usable tool
timeouts keeps the default floor. The function and its doc comment are the
source of the rule and the only place the numbers live; do not restate them
here. A shorter caller deadline still wins when no complete, decoded, correlated
successful response for this invocation is already queued at deadline resolution: `RecoverableTransport.Send` wraps
the caller's context in the envelope before waiting for transport admission,
so queueing consumes the same budget as writing and waiting for a response.
Encoded-size refusal still precedes context refusal and writes no bytes.

A catalog gate can declare a positive Go duration in
`bundle.gates[].evaluation_timeout`. The host rejects values above
`transport.MaxGateEvaluation`. For that gate's `gates.evaluate` request,
stdio and HTTP use the greater of the ordinary plugin limit and
`transport.GateRequestLimit`, which adds admission and reply time. A declared
backstop expiry remains unavailable and exhausts automatic retries. Other
calls retain the ordinary limit. The selected binding supplies the duration.
Evidence cannot change it.

A gate that also declares `validate_evaluation_policy: true` receives
`gates.validate_binding` with `gate_name` and `evaluation_timeout` during
dispatch and worker load. The provider validates its project policy before
execution and returns the matching name and `valid: true`, or a refusal.
This request carries neither occurrence options nor evaluation credentials.

On the deadline arm, the host checks the invocation's mailbox once without
waiting. A complete decoded response with matching request ID and no protocol
error takes precedence over the deadline or a later child exit. This can return
completion evidence after expiry; it does not renew caller authority. A queued
error does not qualify and retains that arm's existing crash/deadline
classification. Every host invocation uses a fresh request ID so a delayed answer
cannot complete a later invocation.

Transport state admission and whole-frame write admission are cancellable.
Stdin writes use the host pipe's write deadline, including explicit context
cancellation. Startup probes the actual pipe for deadline support and returns a
typed `StdinDeadlineError` if the platform cannot poll it; there is no unbounded
write fallback. A cancellation callback is stopped and joined before releasing
write ownership, so it cannot change the next request's deadline.

A failed or incomplete write permanently retires that stream: the host closes
its pipes and aborts the plugin without appending a shutdown frame or replaying
the command. The cancelled writer retains its context error; other requests see
the terminal transport failure. Cancellation after a complete write, or expiry
without an eligible queued success, removes the response waiter and callback but
preserves stream framing. Neither case proves
provider rollback or authorizes retry. Once calls unwind, active-request counts
return to zero and heartbeat can attempt its next ping. A failed ping latches the
existing wrapper failure; its idle hook does not bypass that latch. A subsequent
call may reattempt startup after the existing cooldown. Active commands are
never restarted automatically.

For requests without an eligible queued success, observed-crash retirement and
failure latching are independent of the request's context. Retirement immediately
prevents further writes to that instance. The wrapper latches inline when its lock is free; otherwise its current owner applies
the queued, instance-checked latch before releasing the lock. The cancelled caller
does not wait for that owner. Queued actions coalesce per instance, perform only
state updates, and need no lock-waiting goroutine; an old crash cannot latch a
replacement transport. Returning one completed answer neither makes an exited
stream reusable nor clears a failure latch from another request.

Follow-on effects require their own context admission. Metadata extraction checks
before directory creation and file writing. Browser login checks before opening
the browser and before `login_complete`; MCP login checks before capability/tool
refresh. A skipped follow-on reports the completed retrieval/setup/authentication
and the skipped effect through its existing log/output path. Login setup without
a returned session is not completed authentication. Failure to write a skipped
login status is a separate reporting error preserving setup evidence, surfaced by
the CLI's existing nonzero/stderr path; it does not reclassify the provider RPC.

The HTTP plugin transport uses the same manifest-derived backstop, including for
SSE. Standalone HTTP constructors use the host default. One request context
bounds connection acquisition, headers, body reads, and the final stream event;
an earlier caller deadline or cancellation wins, and progress does not replenish
the budget. Context-aware token providers receive that context too. Arbitrary
caller callbacks must still return cooperatively; no transport deadline can
interrupt application code that ignores its context.

A provider that makes its own outbound calls while serving a request (a remote
daemon provider talking to its service, for example) must bound them **inside**
that envelope. A stuck outbound call then surfaces as a normal protocol error
inside the live stdio request, not as a hung transport, and the host envelope is
not reached in the steady state. The `RecoverableTransport` timeout path is
unit-tested in `internal/plugin` (`transport_stdio_recovery*_test.go`).

## Request deadline and transactional admission

The outer `core/plugin/transport.Request` has an optional string `deadline`.
Nonempty values encode an absolute UTC instant with `core/timefmt.Format`: nine
fractional digits and `Z`. Empty or omitted adds no deadline. Malformed or
noncanonical nonempty values receive `INVALID_REQUEST` before dispatch; wrong
JSON types fail request decoding. As with the existing permissive outer decoder,
JSON null decodes as empty, although the declared schema permits only strings.
This does not change the strict daemon parameter DTO decoders.

`StdioTransport.Send` serializes a per-invocation copy using its effective context
deadline. The recovery layer has already applied the manifest-derived backstop;
an earlier caller deadline wins. Dispatch preparation uses the single budget
established at Prepare entry and retained through Submit, including its earlier
caller/Submit bounds. No new budget starts at the wire hop. This metadata is not
part of Params, RunAdmission, the immutable admission digest or frozen journal
request. Detached cleanup uses its own bounded context. Admitted execution and
lease renewal keep their own existing lifetimes rather than the artificial
preparation deadline.

`transport.RequestContext` validates and derives a cancellable child of the
serve context. The bundled server passes that child to the dispatcher and
cancels it after handling, without cancelling the serve loop. An already expired
request or otherwise-untyped wrapped deadline failure receives the existing
`ProtocolCodeTimeout` (`TIMEOUT`), correlated by request_id. Explicit protocol
errors retain their classification. Successful acceptance remains successful if
cancellation races response construction.

Waiting for a handler slot, an earlier request on the same ordering key, or a
global barrier counts against the original wire deadline. If that deadline
expires in the server queue, the server sends `TIMEOUT` for that request_id
without starting the handler. Canceling the host's response wait sends no cancel
frame. A later request on the same key still waits for any earlier handler to
finish and for its response to be written.

The bundled queue reserves its SQLite writer before checking namespace and
retained admission key/digest. A matching retained admission returns its original
receipt without inserting or resetting its state. For a new admission, it samples
its injectable Go UTC clock and evaluates the context deadline inside that
serialized transaction immediately before INSERT and again before COMMIT.
`now >= deadline` rolls back with the deadline sentinel; the enqueue handler maps
that sentinel to TIMEOUT, never an internal-error fallback. SQL keeps the request
context so cancellation remains active while acquiring the writer and committing.
The pre-commit recheck covers time consumed by INSERT. This is a transactional
admission bound, not a hard real-time promise that physical durability finishes
before a wall-clock instant under arbitrary process suspension.

A lost acceptance response, local cancellation or TIMEOUT is still unknown to
the host. It does not prove that this occurrence was never accepted, nor authorize
restore/abandon cleanup. A retry needs the existing dedup attestation and pinned
namespace, keeps the same admission key/run/session/payload, and gets a fresh
invocation deadline. Matching retained acceptance keeps row count one, even after
the original invocation budget expired. Accepted/pending/unknown journal evidence
blocks compensation by finalization or another invocation. Do not add a new key,
rotate a namespace or infer provider drain from an elapsed deadline.

The optional property is additive for Go peers: an old request decodes without
it and an old Go peer ignores it. An old closed schema validator rejects the new
property. Decoding compatibility does not establish deadline enforcement: ship
the upgraded host and bundled provider together; other providers must adopt the
helper and their own transactional admission checks. No daemon method or protocol
version changes. Local host and plugin processes share wall time; the wire loses
Go's process-local monotonic clock component. Early caller cancellation has no
request-cancel frame and may precede the transmitted bound; uncertainty retention
and same-key reconciliation still apply.

## Other daemon providers

The `daemon` component is a provider contract, not a weft-local feature: another
installed plugin can own it, and the host drives that plugin over the same stdio
protocol. The OSS host makes no direct HTTP calls for remote workers; the host HTTP
backend and `pkg/c2/gen` were deleted, so a remote worker path exists only as a
daemon plugin that makes its own outbound calls. The worker-credential
(`worker_refresh`, `worker_derive_root_credential`) and worker-operator
(`worker_mint_credential`, `worker_revoke_credential`, `worker_list`,
`worker_register`) methods are part of this surface for such providers; weft-local
does not need them for local workers. Which `worker_*` methods another provider
serves is that provider's concern. The host's half of the parity proof is the
frozen-golden contract test
`plugins/weft-local/pluginserver/daemoncontract/bridge_daemon_worker_contract_test.go`; another
provider can mirror it. The host-as-worker is **fail-closed** when remote-worker
intent is present but no trusted remote provider is active
(`internal/cli/daemon_worker_backend_precedence_test.go`); the credential boundary
is [worker-credential-auth-boundary.md](worker-credential-auth-boundary.md).

The **scheduler frontier, completion-lock, gated-transition, task-id lifecycle, MCP
daemon-dispatch, and cost summary** surfaces are served by weft-local, which owns a
local SQLite scheduler and precondition store. A provider without those stores does
not have to implement them. A daemon-protocol change ships in the host and the
bundled plugin together; other providers adopt it on their own schedule.

## Worker plugin loading and gate routing

The host backends that implement this protocol live in `internal/cli`:
`daemon_worker_plugin_backend.go` (worker leaser, task source, lifecycle),
`daemon_worker_retry_policy_backend.go` (`core/worker.RetryPolicyProvider`),
`daemon_scheduler_plugin_backend.go` (`daemon.Queue` and `daemon.ScopeProvider`),
`daemon_transition_plugin_backend.go` (`process.PreconditionRouter`) and
`daemon_lifecycle_plugin_backend.go` (claimer, task updater, escalation, task
lister, work sessions). Each implements a `daemon.DaemonDeps`-shaped interface over
`ComponentRouter.RouteDaemon`, with no plugin types in its signatures.

**Selecting the protocol backend needs a daemon provider.**
`loadWorkerPlugins` and `loadDaemonSchedulerPlugins` discover with
`plugin.DiscoverEnabled`: not the disk-only `Discover`, and never
`DiscoverAllIncludingDisabled`, which ignores `plugins_disabled` and is for static
enumeration only. Which backend is built (remote credential, plain plugin, or a
refusal) follows the daemon owner's declared trust, never credential presence:
[daemon-owner-bindings.md § Worker backend](daemon-owner-bindings.md#worker-backend-and-the-credential-rule).

**`loadWorkerPlugins` must call `pluginMgr.Reconcile`.** Do not regress it to a
manual `Activate(name, ["daemon"])`. Before that was fixed, the worker activated
only the `daemon` (and `gates`) owner by hand and left the ownership map empty.
`ComponentRouter.findProvider("review")` refuses an owner that is not
`StateActive`, so `weft worker` had no review provider even with a review plugin
installed, `HasReviewProvider()` was false, and the gate runner silently fell back
to a pass-through runner that accepted everything. The scheduler path
(`daemon_runtime.go`) had already moved to `Reconcile`; the worker path is now its
mirror, pinned by `TestLoadWorkerPluginsReconcilesOwners`.

**Gate routing per binding.** `buildGateRunner` always constructs the
`workergates` adapter, with the local `review_clean` gate registered. For each gate
it tries, in order: a local gate; the active review owner, if it declares the
name; the active gates owner, if it declares the name in `bundle.gates`
(`gates.evaluate` through `internal/plugin/gates_evaluate.go`, evidence
`WorkflowGateInput`); `review.evaluate` as a fallback for undeclared names; and
otherwise a typed `provider_unavailable`, to which the binding's `on_unavailable`
policy applies (absent means escalate). The adapter snapshots
`OwnerDeclaresGate("gates"|"review")` and `HasReviewProvider` before routing and
annotates every non-local failure with `EvaluationError.Class`; the worker
classifies with a nil inventory and trusts that annotation (missing means
`unavailable`). A failure on ADR 0010's route 4 (an undeclared name forwarded to a
review provider) is `unresolved`; `gates.evaluate` × `unresolved` cannot occur,
because catalog routing requires the gates owner to declare the name. The stock
opt-outs are `design_review` and `code_review` only, via `allow_if_unresolved`
(ADR 0011). A `Reconcile` error that is not the zero-types diagnostic does not skip
root-scoped credential derivation: derivation always runs when pending, and a
failure names both causes. Decisions: ADRs 0010, 0011 and 0012.

The [routed review request envelope](gate-route-envelope.md) defines the
`review.evaluate` params shared by the host and provider.

### Delegated gate authentication

After selecting a gate owner, the host checks that owner's exact component,
method and gate name against its `delegated_gate_methods` declaration. A
declaring gate receives the held pool acquisition's task bearer in negotiated
stdio request metadata. The worker rechecks the captured lease handle
immediately before the send. Gate calls add no daemon RPC and use the existing
lease and renewal payloads. A declared pool invocation without live authority
refuses with `worker_session_unavailable`. An invocation without a pool
acquisition sends an ordinary frame. The provider authenticates in its own
session mode and still refuses a missing or rejected bearer in worker mode. See [the transport contract](../plugins/environment-and-transport.md#delegated-gate-requests).

## Gotchas

- **Tests need the bundled `weft-local` binary staged first.** The daemon e2e/
  app tests boot the real plugin subprocess from the gitignored staged binary;
  `make build` (or the `stage-bundled-binary` make target that `make test`
  depends on) produces it. A clean checkout with only `weft-local.placeholder`
  boots with only the core tools and no SDLC/storage provider, and many tests
  fail spuriously.
- **The handshake EOF race is normalized.** A plugin that crashes mid-handshake
  surfaces as *either* `io.EOF` *or* `os.ErrClosed` ("file already closed")
  depending on FD-teardown timing; `internal/plugin/handshake.go::isEOFLikeReadError`
  normalizes both (and `transport_stdio.go`'s pending-fail path) to
  `ErrPluginEOF` so the error identity is deterministic. It is narrowly scoped to
  EOF and closed-file errors; do not broaden it to swallow real read errors. The
  residual member of this flake family is closed by ORDERING, not normalization:
  stdout is a host-owned `os.Pipe` whose write end is handed to `cmd.Stdout`, so
  `cmd.Wait` can no longer close the read end and discard a buffered final line
  during the handshake (the reaper skips the stdout drain until `StartReadLoop`).
  The host closes the read end itself after `readLoop` EOF, or in
  `GracefulShutdown` after `waitDone`. A plugin that exits with no output still
  reports `ErrPluginEOF`. `TestLifecycle_HandshakeTimeout` asserts the close, and
  `TestLifecycle_VersionMismatchAfterExit` forces the race deterministically; keep
  both.
- **Timing-sensitive packages are serialized in CI.** `internal/app`,
  `internal/plugin`, `test/e2e` run with `go test -p 1 -parallel 1` in
  `make test` — they spawn real plugin subprocesses and starve under parallel
  CI contention. Don't move them back into the parallel set.

## Remaining composition-root imports

The host-process MCP `daemon` tool dispatch path plus the `quest` and review
gate-result adapters already reach the plugin over protocol:
`internal/pluginruntime` reaches dispatch/quest over protocol and keeps only a
neutral `GateResultDecoder` registry for worker gate output.

No production host package imports `plugins/weft-local` any more: the services
track drained `internal/app` and `internal/pluginruntime`, their allowlists are
empty, and `tools/lint-core-purity/exit_gate.go` forbids a new composition
exemption.

## Progress acknowledgments

The synchronous `worker_progress` and `task_log_progress` routes distinguish
`REPORT_REFUSED` (the plugin rejected the write) from `REPORT_UNAVAILABLE` (no
usable acknowledgment). This reuses ADR 0011's `unavailable` meaning; progress
writes have no gate inventory or `on_unavailable` waiver. The plugin owns domain
classification. The host decodes only neutral codes into core's
`ProgressReportError`; legacy `INTERNAL`, unknown codes and transport failures
are conservatively unavailable with the original diagnostic preserved.

Both WorkflowRunner and RunnerRuntime stop on either class and attempt exactly
one ordinary Fail, before further execution, gate retry or completion. This
makes progress storage availability execution-critical: even a transient outage
ends the run, which can be redispatched. Accepted Fail returns joined
`HandledRunError` and `ProgressReportError`; unconfirmed Fail returns
`TerminalReportError` carrying both causes and retains available recovery
material. Pure cancellation retains cancellation semantics; explicit rejection
outranks a racing cancellation. The worker keeps polling unless its existing
terminal-refusal hook requests stop. The scheduler preserves the cause and uses
trusted in-memory delivery bookkeeping to avoid a second Fail; serialized
executor events cannot request this suppression.

The local plugin appends a checked diagnostic receipt to `task_progress`, without
changing lifecycle state or recursively calling LogProgress. Its notes JSON has
`kind: progress_report_failure`, `schema_version: 1`, `outcome`,
`attempted_percentage`, `attempted_message`, and `cause`. The attempted message
retains the workflow cursor when supplied. Operators can read it through storage
list `task_progress` or SQLite and compare it with lifecycle history. The receipt
is a failed attempt, not a successful progress acknowledgment. If persistence
fails, the error explicitly says evidence was not recorded; no new durable row
is guaranteed during a store outage. Structured ERROR logs and returned typed
errors still carry the diagnosis, and unconfirmed terminal delivery uses the
existing refusal counter/hook.

Out-of-tree producers must emit the additive codes to gain precise attribution;
older producers fail unavailable. Embedders must update their core pseudo-version
pin/vendor copy and preserve both joined outcome types. This contract covers
synchronous TaskSource acknowledgments; asynchronous ProgressEvent notifications
and opportunistic `worker_output` flushing retain their separate behavior.


## Workflow-state entry acknowledgments

Workflow execution requires an explicit synchronous state-entry method on the
`daemon` component. The declarations in
[`workflow_state.go`](../../core/plugin/daemonproto/workflow_state.go) and
[`scheduler_lifecycle.go`](../../core/plugin/daemonproto/scheduler_lifecycle.go)
define the shared wire contract:

| Method constant | Wire method | Required request JSON | Successful result JSON |
| --- | --- | --- | --- |
| `MethodWorkerWorkflowState` | `worker_workflow_state` | `{"lease_token":"opaque-token","from":"previous-state","state":"entered-state"}` (`WorkerWorkflowStateParams`) | `{"state":"entered-state"}` (`WorkflowStateResult`) |
| `MethodSchedulerLifecycleApply` | `scheduler_lifecycle_apply` | version, complete acquisition, effect ID, command digest and `workflow_state` command | exact acquisition and committed state receipt |

Identifiers and `state` must be nonempty. `from` is a required string: an explicit
empty string denotes the first entry of a run; a nonempty string names the
execution state traversed from. Missing or null `from` is `INVALID_PARAMS`, not a
run start. Both names are opaque workflow cursors, not desired storage statuses
or host-resolved workflow identity. The plugin obtains the actor from its existing
worker/lifecycle identity. It must echo exactly `{"state":"entered-state"}` only
after accepting the entry and persisting the required transition/audit. `{}`,
`null`, empty state and a different echo are not acknowledgments. Missing methods,
capabilities and malformed/mismatched echoes fail unavailable, with no flag or
success fallback.

WorkflowRunner's first entry sends `from:""`, including a run starting at its
terminal target. Every subsequent entry reports an actual traversed edge before
ordinary progress, engine or gate execution. It includes intermediate gate-source
states, returns from a distinct gate source for revision, and rejected auto-gate
returns. Progress and retry attempts that remain in the same state do not send
another entry. A genuine self-loop traversal sends equal, nonempty `from` and
`state`, once. The neutral core extension is
`EnterWorkflowState(ctx, token, from, state)`; flat RunnerRuntime has no cursor and
sends no entries. A failed/uncertain acknowledgment ends the run; entry messages
are not automatically resent. Each explicit edge message is a traversal, not an
idempotent progress observation.

Weft-local derives the mapping from executor actions, declared claim targets and
the design gate edge. A nonterminal state with action `design` retains its design
role; every other nonempty executor action maps to `in_progress`, regardless of
its spelling or the state's name. Nonterminal nonwork claim targets map to
`claimed`; terminal states remain observations, including terminal claim targets
or states carrying action metadata. A design state with no reachable design gate
edge keeps its design role and derives no `design_ready`/`ready_for_implementation`
role, so the state itself can be entered; leaving `needs_design` for work still
requires the normal design path, so such a state cannot exit straight to work.
Ambiguous design gate edges remain refused. A claim cursor during an already
owned `in_progress` session is also an observation: it does not rewind storage or
repeat the prior work-entry checks between work stages. Its own execution-edge
bindings still apply. Its stock projection is:

| Workflow state | Storage intent |
| --- | --- |
| `claimed` | `claimed` |
| `needs_design` | `needs_design` |
| `design_ready` | `design_ready` |
| `ready_for_implementation` | `ready_for_implementation` |
| `in_progress` | `in_progress` |
| `todo`, `verified`, `reviewing`, `waiting_for_human`, `escalated`, `blocked`, `completed`, `cancelled` | Observation only; existing terminal reporting owns completion/failure/claim cleanup. |

Only an exactly owned work/design session accepts entries or ordinary progress.
`LogProgress` never changes lifecycle status. Design tools may advance storage
ahead of the runner; the existing narrow design-stage no-ops do not rewind it.
The plugin derives storage intent from the definition and validates storage
legality with its configured lifecycle, independent of execution-state names.

For nonempty `from`, the plugin first verifies the execution definition declares
`from -> state` (including an explicitly declared self-loop). It then selects only
that execution edge's preconditions inside the guarded Transition, replacing the
storage-edge selector. Bound edges still evaluate when storage status is unchanged,
using an OCC-protected write without a status-history row. An undeclared edge
refuses even if it has no bindings. For empty `from`, no execution edge was
traversed in this run: a changed storage projection uses the normal storage-edge
preconditions; an unchanged projection evaluates none. Thus stock implementation
entry still enforces approved design on `claimed -> in_progress`, with one selector
per entry. A prior guarded direct update followed by a new run starting at the same
state is admitted without evaluating that earlier edge again. Custom execution
names and actions need not match storage vocabulary.

Accepted entries append a checked diagnostic `task_progress.notes` receipt with
`kind: workflow_state_entry`, `from`, `state`, `before`, `after`, `changed`, and
`actor`, preserving the latest progress percentage. The receipt transaction checks
owner/version. These receipts do not authorize entry or supply predecessors; no
claim/digest cursor inference or reserved progress-note format is required.
A refused edge or predicate uses `REPORT_REFUSED`; infrastructure/audit failures
use `REPORT_UNAVAILABLE`. The failure receipt records the attempted `operation:
workflow_state`, `from`, and `state`. Both stop before subsequent work and send
exactly one ordinary Fail. Unconfirmed Fail preserves recovery evidence; the worker
continues polling. A receipt failure after a lifecycle write is disclosed as
failure, without promising rollback of a separately committed write. Direct updates
retain their guarded selector; scheduler transition queries remain check-only.

Out-of-tree plugins must adopt **both** methods, the required `from`
field (including explicit empty run start), the new core reporter signature and
matching echoes, update their core pin/vendor copy, remove their own progress
auto-promotion, and test guarded state mapping and terminal ownership themselves.
A peer missing the method or acknowledgment fails immediately. An old producer
omitting `from` is rejected by the new plugin. An old consumer that recognizes the
method but ignores the new field cannot be detected by the unchanged state echo:
there is no version negotiation, so deploy both upgraded peers together. An old host with a new local plugin emits no entry: progress can
leave storage `claimed`, and local Complete-from-claimed still works. That mixed
version/flat behavior does not provide workflow-entry enforcement; ship bundled
host and plugin together. Another provider's Complete-from-claimed behavior is not
established by the local tests and must be verified by its owner.

### Worker capacity at registration

The host derives the worker identity and lease admission bound together from
validated daemon configuration and the available executor registry. The bound is
the minimum of the global cap and each available executor cap, for every
workspace shape; a `persistent_project` worker runs each lease in its own
managed worktree and refuses to start without that provisioner
([worker-lease-lifecycle.md § Concurrency](worker-lease-lifecycle.md#9-concurrency)). The host passes
that same `identity.MaxParallel` to the existing loop semaphore and sends the
identity through `worker_register`; no wire field or plugin implementation is
added. See [worker lease concurrency](daemon-config.md#worker-lease-concurrency)
for precedence, validation errors and capacity diagnostics.

Fresh `weft worker register --config <path>` uses that same authority. A startup
using an existing worker credential instead uses `preRegisteredLifecycle`: its
registration shim validates the credential through a heartbeat and does not send
new identity metadata. Thus current local admission can differ from stale remote
inventory after config, root or binary availability changes. This host change
cannot refresh stored remote `max_parallel` or perform operator registration with
worker credentials.

## Additive transient renewal-attempt errors

`worker_renew` may return `RENEWAL_TRANSIENT`, an unconfirmed attempt rather than `LEASE_LOST`. Existing methods, loss codes and successful acknowledgment keys retain their contracts. The shared encoder/decoder is `daemonproto.RenewalTransientError` / `DecodeRenewalError`; framing remains in `core/plugin/transport`.

Private error details echo `execution_id`, `task_id` (possibly empty for neutral taskless authority), `lease`, and `run_binding` when the captured run exists, plus a narrow `category` and `phase`. Categories are `deadline_exceeded`, `context_canceled` and `store_busy`; phases identify renewal UPDATE, authority read, provider task-owner read or rebind. Raw SQL/driver messages are never serialized. The host validates the exact captured identity and recognized category/phase. Missing, malformed or mismatched facts refuse; the response supplies no TTL, expiry extension or workflow acknowledgment.

The bundled provider classifies wrapped context sentinels and numeric SQLite BUSY/LOCKED primary codes, including extended BUSY variants. Printable substring matches, permission/corruption/schema failures and generic INTERNAL are not retryable. Conversion is scoped to renewal. Provider-internal replay after a proven pre-COMMIT rollback does not convert anything on the wire; returned progress, state, audit and terminal failures retain their required-acknowledgment rules. Actual evaluated authority loss takes precedence over a transient cause.

Only rolling renewal with a prior confirmed grant can retry, using the limit and
backoff in `core/worker/lease_renewal_retry.go:requestRenewal` strictly before its
unchanged conservative deadline. A reply is awaited against that confirmed
deadline, not one heartbeat: cadence is a liveness frequency, while the deadline
bounds authority already held. A slow valid success can renew; a pending call
cannot extend expiry or overlap a replacement. Exhausting completed bound
transient retries, or lacking room for backoff, ends that campaign without loss
or acknowledgment: attempt failure is not authority loss. Releasing the local
attempt and pool queue entry lets the next registered tick or heartbeat scan
retry, with per-campaign work still bounded by the same retry policy. Confirmed
expiry still revokes through the independent watchdog and effect-admission
checks; errors cannot move that deadline.

Terminal settlement closes renewal admission and cancels the pending request,
then joins the local campaign without waiting for provider return. This is local
abandonment, not an acknowledgment or loss: frozen delivery uses only existing
confirmed authority within `executor.TerminalDrainBudget`. No retry or new
renewal starts during settlement. Matching definite provider loss still wins
before terminal confirmation; local request cancellation and late success grant
nothing. Bootstrap and cancelled/lost execution cannot start retries.

Old clients reject the unknown additive code, and old providers continue
returning unavailable loss, so mixed peers may lose availability but never gain
authority. Upgrade the host and bundled provider together. Other providers can
adopt the neutral error contract without importing SQLite or SDLC storage.

### Pool submission dedup namespace

`run_contract` version 1 optionally returns `pool_admission_dedup` with the exact
string `same-key-same-digest-retained-v1` and a nonblank `dedup_namespace_id` (at
most 512 bytes). Absent or false attestation does not enable resend. Unknown
strings, true, null and other malformed shapes are rejected by shared decoding.
An enabling contract without its namespace is invalid. weft-local uses
`weft-local-sqlite:v1:` plus its existing durable store UUID, never provider name.

A bound `enqueue` parameter envelope carries `expected_dedup_namespace_id` separately
from its immutable request payload. An attesting provider compares it with the
actual ledger identity inside the queue writer transaction, before dedup lookup
or insertion. Mismatch returns CONFLICT with no acceptance. A bound successful
response echoes `dedup_namespace_id`; missing or different echo is unknown to the
host. Old unbound callers retain their first-submission contract. See
[dispatch submission journal](dispatch-submission-journal.md) for retries,
retention and `weft dispatch-recovery inspect|begin|complete`.

## Strict JSON field names

Daemon parameter DTOs use [strict-json-v1](strict-json-decoding.md). Keys must
match their declared spelling exactly; unknown fields, duplicate keys, folded
aliases at any depth and trailing values require a host/plugin upgrade. Worker
gate records use canonical `task_id` and `gate_name` only. Upgrade host and
provider together; legacy aliases have no compatibility window. Protocol error
codes remain stable and strict refusals carry `strict_json_upgrade_required`.
Complete operation DTOs are decoded before extracting lease authority. Open
request fragments retain their owner-defined schemas and validate original
bytes before exact-key selection.

`GateEvaluationRecord` schema version 2 adds `effort,omitempty` alongside
the existing `gate_reason,omitempty`. Weft-local reads prior records with
missing effort as an empty string. Worker, scheduler, direct pool and
task-backed ad hoc delivery select version 2 for a daemon declaring
`daemon:gate-evaluation-v2`. With an older provider the host projects an
empty-effort record to version 1 before forming the command. A populated
effort requires a provider upgrade and follows required audit recovery on
refusal. Frozen operations keep their original bytes and digest.

### Dispatch gate lines and MCP task status

The foreground dispatch gate line carries run identity (`run`, `attempt`,
`seq`), evaluation details (`gate`, `edge`, `evaluation_attempt`, `outcome`,
`policy`, `audit`), and diagnostics (`class`, `error_class`, `reason`,
`diagnostic`). The verdict explanation has its own always-present
`gate_reason` key, distinct from the dispatch `reason` key that comes from
`UnavailableReason`. Go's `%q` escapes the verdict explanation and formats an
empty value as `gate_reason=""`. The `diagnostic` key comes from `Diagnostic`.
The exact format is the gate-line formatter in
[`internal/cli/dispatch_output.go`](../../internal/cli/dispatch_output.go).

`weft tasks watch <task-id> --snapshot` reads one JSON execution status report
from a remote daemon provider. Completed or failed reports can include
`gate_evaluations` from the provider's `gate_evaluations` method. Use
`--verbosity quiet` to omit the output field. For lifecycle status, use
`weft tasks get --task-id <task-id>`. For in-process executor capacity and
work-session provenance, use MCP `worker action=list view=registry`.
Each host `GateEvalSummary` has `gate_name`, `attempt`, `passed`, and
`violation_count`. Its `GateReason string` field uses the JSON tag
`gate_reason,omitempty`. The host's plain JSON decoder reads the provider's
`gate_reason` directly into that field. The JSON encoder omits an empty string.
An older provider can omit the field, and an older host ignores it when present.

## Independent artifact-stage extensions

The optional artifact contract extensions `stage-actors-v1`, `artifact-inputs-v1`
and `revision-routing-v1` are negotiated together for restricted stage principals.
They add exact source publication `inputs` and an optional revision-only
`next_state` acknowledgment. Both wire ends continue using daemonproto closed
decoders; unknown fields and changed sealed inputs refuse before effects.
The outer task-coordination intent retains the acquisition author; a separate
embedded stage binding is authorized by its admitted and observed RunState visit.
See [independent design stage](independent-design-stage.md) for the complete
identity, revision, capability and failure contract.

## Human questions on refused ad hoc publications

A provider that can pause a task and list its pending decision may advertise
`adhoc-artifact-escalation-v1` in `artifact_hook_contract.extensions`. The host
can then select `artifact_escalation_version: 1` on the signed ad hoc
`artifact` command for a sealed `publish`. The selector belongs beside
`artifact` in the command. It is independent of feedback negotiation.

An older host ignores the extension string. A newer host omits the selector
for a provider without the extension. **Never send an artifact event without
explicit selection**. An absent or zero selector preserves ordinary behavior.
An old host will reject an unsolicited event. Inspect outstanding operations
with their original commands and compatible readers before downgrading.
Pool requests, prepare, read and archived receipts retain their contracts.

On a selected publish the provider may return a v2 result with a v2 receipt
from `NewAdhocEffectReceipt`. Use phase `refused`, a nonblank `refusal` and
`artifact_reason` equal to `ARTIFACT_HOOK_FAILED`. Omit `artifact`, `claim_result`
and `refusal_kind`. An ordinary refusal still omits `event`. For a question,
supply this shape for `receipt.event`, using the bound task ID.

```json
{
  "task_id": "task",
  "reason": "HUMAN_REVIEW_REQUESTED",
  "gate_history": null,
  "revision_count": 0,
  "revision_budget": 0,
  "task_spec": null,
  "question": "Which retention period should we use?",
  "options": ["30 days", "90 days"],
  "metadata": {"review_session_id": "review-42"}
}
```

The refusal event requires exactly one metadata key, `review_session_id`.
**No other metadata keys are allowed**, including telemetry and tracing keys.
The ID must be a public reference, never a credential or engine session locator.
Supply 1 to 16 ordered options. The question, each option and the ID must be
nonblank, trimmed, free of control characters and at most 512 UTF-8 bytes each.
Use display-safe text. Gate history may also be empty. Omit the diagnostic,
target engine and dehydration payload.

The provider retains the exact refusal for replay. After journal confirmation
the runner builds the host event and sends one normal signed `escalate`.
Only that terminal operation pauses the task. The provider must durably record
the pending decision or its delivery intent before accepting, and echo the
full terminal event. Inspection never issues a second terminal operation.
The foreground run ends. Read the question, options and review reference with
MCP `worker` action `escalations`. An answer does not automatically restart
the run. Any continuation requires separate authorization and workspace evidence.
The bundled weft-local provider does not advertise this extension.

## Workspace-root attestation extension

Supporting local gates providers expose `gates.workspace_root_contract` v1 and
accept optional `lease_root_context` beside `evidence_json` on `gates.evaluate`
and `workflows.transition`. This host-issued context is never engine evidence.
It selects an exact directory in the owning host's process-local registry, and
requires a fresh authenticated permit bounded by the acquisition's ordinary-effect
fence and acknowledged renewal TTL. See [attested lease roots](attested-lease-roots.md)
for bootstrap, framing, failure behavior and crash/replay controls. The extension
adds no registration tool and no SDLC policy to the host.

## Stdio child signals and host lifetime

On Unix, the host starts each stdio plugin with `Setpgid=true, Pgid=0` before
exec. A foreground worker's terminal process-group SIGINT therefore cancels the
worker without also cancelling its plugin peer. Prepared terminal reports retain
their original authority and drain budget; after tasks and cleanup join, the
worker stops and joins heartbeat, then deregisters through that same peer. Only
after the loop returns does manager shutdown send the shutdown frame, close stdin
and use the existing bounded direct-child TERM/KILL fallback. A PID-directed
`worker stop` requests this same drain; returning from that request is not a join.

The bundled child also consumes a separate host-lifetime pipe before plugin
initialization. Host exit, including SIGKILL, closes its sole writer; the child
observes EOF independently of synchronous request handling. It cancels its run
context and forces process exit after `hostlifetime.DefaultGrace` if initialization,
a handler or deferred cleanup has not returned. Normal shutdown retains the writer
until transport teardown, so this watchdog does not interrupt worker drain.
See the [boot descriptor contract](../plugins/environment-and-transport.md#host-lifetime-descriptor).

Group separation preserves parentage and does not change census ownership. EOF,
a signal or a dead host is not a terminal acknowledgment, deregistration or proof
that arbitrary descendants drained. Unknown terminal delivery retains recovery
semantics. Other plugin authors must adopt the lifetime monitor themselves;
standalone/older-host execution without the descriptor retains ordinary stdin EOF
behavior. Darwin and Linux share this pipe mechanism; no parent-death signal is
required. A suspended or unscheduled process cannot give a wall-clock exit promise.


## Optional process-drain holding contract

The selected daemon binding's existing manifest capabilities list advertises
`execution:process-drain-hold-v1`. This token promises holding, held-list visibility,
audited release and retained-workspace admission together. The host freezes that
binding's declaration in both worker backend constructors; a different plugin's
capability never enables it. This uses existing discovery and no negotiation RPC.
The bundled local provider declares it; other providers must complete the full
contract before advertising it.

WorkerFailParams, WorkerLeaseLostParams and WorkerEscalateParams carry optional
`process_drain` only to a declaring provider. Its typed state is `proven_drained`
or `unknown`, with retained ProcessEvidence. A declared provider treats an absent
field from an old worker as unknown and holds capacity. An undeclared provider
receives the unchanged legacy shape: its strict decoder would reject the new
member. For this hold-only contract there is no stripped retry after rejection
or additional process-drain version negotiation. The distinct recovery contract
below requires explicit selection and refuses old peers at its admission boundary.
Legacy retirement remains an explicit
limitation with a safe WARN and latest-local runtime marker, not a hold guarantee.

When the selected provider declares `execution:process-drain-no-engine-launch-v1`
alongside hold and recovery support, a worker Fail after a refused workflow
notification may carry an empty `proven_drained` aggregate marked
`no_engine_launch`. The worker can select this proof only before entering any
engine invocation. Under the terminal mutation's lease fence, weft-local checks
the captured recovery grant and requires zero launch records for that acquisition.
The acknowledged Fail retires capacity through ordinary settlement. Older
holding providers receive unknown evidence for this refusal and retain the slot.
Lease loss, escalation, listings and recovery proofs retain the ordinary drain
decoder and its launch-evidence requirements.

The plain `worker_list` request for a daemon advertising `daemon:worker-fleet`
sends null. The provider returns at most one item per opaque `worker_id`.
The optional, case-sensitive `status` describes its observation at the listing
snapshot.

- `reachable` means active registration and accepted, authenticated worker
  contact within the provider's freshness window. A heartbeat or equivalent
  runtime observation must be attributable to the worker.
- `stale` means the provider still returns an active registration whose last
  qualifying observation has aged beyond that window.
- `absent` means the provider positively confirms there is no active
  registration in the queried scope.
- `unknown` means evidence is missing or inconclusive. The host uses this
  verdict for omitted, empty, and unrecognized values.

Registration, credential issuance or refresh alone, and matching labels
supply no qualifying observation. A failed heartbeat or refresh, including
HTTP 401, leaves the previous qualifying observation unchanged. A failed list
or omitted item supplies no absence evidence. The host reads reachability
from `status` independently of the optional provider-defined `last_seen`
timestamp. A provider can set `last_seen` at registration, so it is not itself a
qualifying observation. Weft names no freshness window; it is provider-defined. The strict plain response carries no process-drain fields or
`observed_at`. Providers use the existing status field and the host assigns
the roster's `remote_reported` evidence.

Opted-in WorkerListParams sends
`include_process_drains:true`; old strict providers reject that member, mapped by
the host to the typed message “provider <name> does not support process-drain
listing”, without a silent weaker retry. Opted-in results include provider time
and per-worker process-drain entries, including held debt for orphaned workers.
Each entry carries hold identity/revision, evidence and observation/hold times for
age. Execution correlation can be `unavailable` with execution_id omitted. The
host validates entries independently and produces `invalid_entry` diagnostics for
malformed entries; a provider may never emit that host-only state. A diagnostic
entry cannot be used to release a hold.

The existing worker_release_hold method is the sole explicit capacity override;
its command, actor provenance, immutable audit, revision CAS and exact replay
contract are documented in [worker lease lifecycle](worker-lease-lifecycle.md#audited-process-hold-release).
It neither proves death nor clears retained process material. Its wire and audit
remain unchanged when recovery is selected. Both runners retain
one finalizer and one terminal report per lease, including coincident timeout and
external-effect Escalate.


## Process-drain recovery ownership and routing

`execution:process-drain-recovery-v1` is the selected serving provider's promise
of durable launch custody, complete recovery inventory and transactional census
resolution. Activation binds the host gate and provider handlers/store together.
The required process version and native origin must be captured before a grant
and echoed before engine effects or saved-grant execution. Missing support,
version or origin refuses recovery admission; no field stripping, lower-version
resend, absent-census proof or alternate Fail/release call weakens that refusal.
Historical non-executing reads and exact audited-release receipt replay retain
their own contracts. Existing capability declarations supply selection; there is
no additional negotiation method.

The declaration owner is
[core process recovery](../../core/plugin/daemonproto/process_recovery.go).
It owns `worker_process_record` and `worker_process_recovery_apply`, their strict
codecs, host identity, launch/history records and operation receipts. The former
ACKs only BeforeStart/pending, Started/leader and Finished/evidence with final
typed facts. The latter has closed begin_census, finish_census and read_receipt
actions; receipt read performs no mutation or sampling. The bundled provider's
[worker registration](../../plugins/weft-local/pluginserver/bridge_daemon_worker.go)
registers both handlers. Its
[recovery bridge](../../plugins/weft-local/pluginserver/bridge_daemon_worker_process_recovery.go)
authenticates their ingress; the
[store owner](../../plugins/weft-local/internal/storage/sqlite/queue_process_recovery.go)
persists launch custody, pending intent and append-only receipts.

The [host run envelopes](../../internal/daemon/daemonproto/run_contract.go)
and [worker envelopes](../../internal/daemon/daemonproto/worker.go) compose that
public contract with lease/resolver selection and the existing worker_list
recovery opt-in. Their [custom encoders](../../internal/daemon/daemonproto/worker_run_encode.go)
preserve selected framing; their [selected decoders](../../internal/daemon/daemonproto/process_recovery.go)
require version/native origin. The [raw listing decoder](../../internal/daemon/daemonproto/worker_decode.go)
keeps malformed recovery entries visible and rejects unsolicited enrichment on
a drains-only read. Public status validation belongs to
[core process drains](../../core/plugin/daemonproto/process_drain.go); there is
no mirrored C declaration in the host package.

The host [recovery command](../../internal/cli/worker_recover_hold.go) owns the
explicit list/begin/census/finish flow and stateless receipt preflight. Native
identity and process observation belong to `internal/procidentity`; pure retained
proof interpretation and final facts belong to `core/execproc`. The registered
provider bridge supplies authenticated stdio ingress and the original-acquisition,
current-generation and hold-revision transaction, with serialized operation-ID
ownership and immutable receipt history. The exact begin ID binds its saved
generation fence; no execution grant, recovery token or TTL is added. Every new
apply validates the current fence; an already committed receipt may be read or
replayed after later transitions without applying again.

`worker_release_hold` retains its declaration in
[core audited release](../../core/plugin/daemonproto/process_hold_release.go),
its independent operator authentication and its original audit/output contract.
Proof and waiver use the same store CAS/eligibility owner. An unknown or interrupted
census cannot invoke that waiver automatically, clear pending by time, resume a
workflow or clean retained material. Plain and drains-only listing keep their
unenriched shapes. The recovery command's usage, limits and exits are specified
in [worker lease lifecycle](worker-lease-lifecycle.md#recovery-census-command-contract).
