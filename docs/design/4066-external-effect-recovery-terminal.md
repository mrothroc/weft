# Terminal handling for external-effect recovery

## Problem analysis

On base `fc9dca3733600b6e04cc399147fa9335a27a91d1`, an external-effect recovery
refusal ends the invocation without settling the execution. In the observed
incident, the provider re-granted the execution roughly every ten minutes after a
manifest decode failure. Each attempt retained another worktree and branch. This
design applies to all recovery causes. The manifest decoder fix is separate.

`ExternalEffectRecoveryError` means the runner cannot establish the state of the
managed workspace's external-effect evidence. Engine entry may or may not have
occurred. The scope is `configured_git_refs_v1`. The observations cover configured
Git references and do not establish who wrote them or the state of other systems.
[Runner contract](../architecture/runner-contract.md#configured-external-reference-observations).

| Producer on the base | State at refusal |
| --- | --- |
| `ExecuteObserved` at `core/executor/external_effect.go:158` and `core/executor/external_effect.go:164` | The pre-invocation manifest write or fenced transition to `pending` failed. The new invocation has not started. |
| `ExecuteObserved` at `core/executor/external_effect.go:218` | After engine return, postcheck, configuration, attribution or pending-manifest validation could not settle the observation. The pending evidence remains. |
| `ExecuteObserved` at `core/executor/external_effect.go:251` and `core/executor/external_effect.go:253` | The post-invocation manifest could not be prepared or the exact pending ordinal could not be settled. The recovery error can be joined with an observed violation. |
| `CheckExternalEffectsSettled` at `core/executor/workspace_external_effect_record.go:108` | The record lock, identity, version, marker or manifest could not be verified, or the record is pending or records a violation. Called before invocation at `core/executor/external_effect.go:133` and before success capture at `core/executor/runtime.go:584` and `core/worker/workflow.go:381`. |
| `CheckCheckpointExternalEffects` at `core/executor/workspace_external_effect_record.go:141` and `core/executor/workspace_external_effect_record.go:165` | The helper refuses a nonabsolute path, or the saved grant, identity, record version, settled marker or manifest cannot be verified. Startup calls the helper for absolute paths after binding and renewing the saved grant and before expiry, rehydration or gate replay. Startup classifies nonabsolute paths as corrupt checkpoints. `core/worker/loop_resume.go:63`, `core/worker/loop_resume.go:88`, `core/worker/loop_resume.go:106`, `core/worker/loop_resume.go:130`. |

At engine entry and retry boundaries, `FinalizeExternalEffect` recognises recovery
and returns the raw cause before making a report. Success validation and checkpoint
startup return the cause directly. On the live run paths, `FinishRun` treats it as
unreported recovery and holds the workspace. The workflow adapter returns it
before terminal-refusal, handled-outcome and generic fallback classification.
The worker then retires the renewal handle. The workspace hold protects evidence
locally and supplies no disposition to the grant owner.
`core/executor/runtime.go:422`, `core/executor/runtime.go:466`, `core/worker/workflow_retry.go:309`,
`core/executor/external_effect_terminal.go:13`, `core/executor/run_finalizer_outcome.go:223`,
`core/executor/run_finalizer.go:564`, `core/worker/run_once_body.go:37`,
`core/worker/run_error.go:27`, `core/worker/loop_lease_loss.go:52`.

The other branches of `recoveryOutcome` are outside this terminal-selection
change. `ArtifactRecoveryError`, `WorkspaceResultRecoveryError` and
`GateEvaluationRecoveryError` can stop before any report is sent.
`TerminalReportError` can leave an attempted report without confirmation.
Each can reach lease expiry without a committed disposition. The evidence rule
below still applies independently. General no-report cases are a follow-up.
`core/executor/run_finalizer_outcome.go:225`,
`core/executor/run_finalizer.go:355`, `core/executor/run_finalizer.go:564`.

## Proposed solution

End a live acquisition with one inspection escalation. Confirmation ends the
execution's eligibility for automatic grants under the existing settlement
contract. The bundled provider holds an execution for inspection when its
expired attempt meets the evidence rule below. The hold survives restarts and
positive process-drain evidence.

Scope is the shared worker and finalizer, bundled provider storage and recovery
listing. The completed change closes the incident mechanism for the bundled
local provider. Hosted deployments remain pending adoption of the same fence.
Workers keep their existing managed admission on either provider and send the
same escalation. The coordinator relays a parity request to the hosted
grant-service owner. [Hosted parity handoff](#hosted-parity-and-other-follow-ups).

| Boundary | Report |
| --- | --- |
| Finalizer | `TerminalReportEscalate` with `event.reason = EXTERNAL_EFFECT_RECOVERY_REQUIRED`. The reason already exists in diagnostics. It becomes an escalation reason in the existing report kind. |
| Pool | `worker_escalate` with the existing `WorkerEscalateParams`: `run_contract_version`, `run_binding`, `execution_id`, `lease` (token and generation), matching `lease_token`, `event`, and negotiated `process_drain` where applicable. `internal/daemon/daemonproto/worker.go:27`, `internal/daemon/daemonproto/worker.go:134`, `internal/daemon/daemonproto/lease_loss.go:23`, `internal/daemon/daemonproto/worker_decode.go:95`, `internal/cli/daemon_worker_process_drain.go:40`. |
| Ad hoc | The task-backed adapter submits its existing `escalate` command with the reason as `message` and the full `event`. The taskless adapter journals the same event in its host-owned `escalate` operation and exposes it in the run observation. Both placements use `RunOnce`. `internal/daemon/taskcoord/reporter.go:48`, `internal/daemon/adhoclease/reporter.go:27`, `internal/daemon/adhoclease/reporter.go:71`, `internal/daemon/dispatch/dispatch.go:629`, `core/worker/loop_lease_loss.go:191`. |
| Settlement | Pause a task through its existing escalation lifecycle. Use the existing exact-grant mutation, escalation outbox, queue sweep and scheduler feedback with their current receipt and refusal semantics. `plugins/weft-local/pluginserver/bridge_daemon_mutation.go:194`, `plugins/weft-local/pluginserver/bridge_daemon_mutation.go:226`, `plugins/weft-local/pluginserver/bridge_daemon_worker_terminal.go:82`, `plugins/weft-local/pluginserver/bridge_daemon_worker_terminal.go:121`, `plugins/weft-local/pluginserver/bridge_daemon_worker_outbox.go:29`. |

Use the bound `task_id` and available `task_spec`. Start the question with
“External-effect recovery required” and append a bounded, allowlisted cause such as
“the attribution manifest could not be decoded” or “the previous invocation remains
pending.” Give one option, “Inspect retained work and external-effect evidence.”
Include `scope`, `external_effect_reason`, and verified `run_id`, `worktree_path`,
`result_branch`, stage and invocation metadata when available. An unverified
location is an inventory gap. Leave target and dehydration unset. Supply actual
revision counts where available and use the existing empty defaults for absent
history and counts. The wire reason stays fixed. Use bounded cause values such as
`attribution_manifest_unavailable`, `attribution_manifest_invalid`,
`attribution_manifest_identity_mismatch`, and the existing observation reasons
`evidence_write_failed`, `evidence_unavailable`, `attribution_unavailable`,
`postcheck_unreadable`, `unsettled_invocation` and `legacy_unobserved`.
Preserve a safe operation label when a write fails. Classify manifest failures
at source without changing decoder behaviour. Use a generic bounded cause for
unknown failures. Keep the question and metadata
free of arbitrary errors, endpoint URLs, credentials and ref deltas. The question
must name the cause because the operator-facing escalation renders it, while the
machine reason may appear only in history or an internal event.
`core/executor/workspace_external_effect_manifest.go:56`,
`core/executor/runtime_escalation.go:40`,
`internal/daemon/scheduler/task_source_adapter.go:227`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_outbox.go:176`.

## Technical decisions

### One selection and finalizer

- Keep recovery classification at the initial execution, transient retry and
  workflow invocation boundaries so the typed cause stops dependent work before
  gate, timeout or retry handling. Select the recovery Escalate at the shared
  finalizer's end-of-run boundary before the unreported-recovery branch. Both
  `RunnerRuntime.Run` and `WorkflowRunner.runWithFinalizer` already enter this
  boundary, including their success validations and direct public runner calls.
  Use the workspace already captured by the finalizer. An existing prepared or
  confirmed selection and a `TerminalReportError` take precedence over a
  nested recovery cause. The `RunOnce` adapter propagates handled, refused,
  and unsubmitted recovery outcomes without a fallback. `core/executor/runtime.go:306`,
  `core/executor/runtime.go:337`, `core/worker/workflow.go:183`, `core/worker/workflow.go:193`,
  `core/executor/run_finalizer.go:146`, `core/executor/run_finalizer.go:564`,
  `core/worker/run_once_body.go:37`.
- At checkpoint startup, route the typed refusal through a finalizer bound to
  the exact saved grant and current renewal handle, using the guarded startup
  reporting path. Preserve the precedence of an explicitly held blocked gate.
  Validate the material identity read-only. Recovery starts no rehydration,
  provisioning or gate replay. Reuse `WorkerLoop.resolveSavedRun` through
  `ResolveRunBinding` and the saved-grant renewal. The bundled owner's resolver
  can refuse with a specific retained-recovery disposition when it verifies
  the exact grant's durable hold or confirmed recovery escalation. That
  refusal is a new wire outcome: protocol code `RUN_BINDING_RECOVERY_RETAINED`
  in `internal/daemon/daemonproto/errors.go`, returned by the plugin's
  `worker_resolve_run_binding` handler and decoded by the worker's daemonproto
  decoder into a typed sentinel. Both ends use the shared decoder. Add the code
to `IsKnownProtocolCode` in `internal/daemon/daemonproto/known_protocol_codes.go`
so host diagnostics name it, and pin it in a wire test. A test pins
  that an older provider's ordinary bind refusal still takes the existing
  startup handling. Leave that
  checkpoint for listing and continue startup. An ordinary bind or renew
  refusal retains the checkpoint and follows existing startup error handling.
  It does not establish retirement or hold. A new grant cannot report for it.
  `core/worker/run_admission.go:39`,
  `internal/daemon/daemonproto/run_contract.go:17`,
  `plugins/weft-local/internal/storage/sqlite/queue_resume.go:137`,
  `plugins/weft-local/internal/storage/sqlite/task_completion_lock.go:307`.
  `core/worker/loop_resume.go:24`, `core/worker/loop_resume.go:55`, `core/worker/loop_resume.go:97`,
  `core/worker/loop_resume.go:115`, `core/worker/loop_resume.go:506`, `core/worker/loop_resume.go:526`.
- Use the normal freeze, required state preparation, guarded delivery and receipt.
  A workflow closes its open visit with the recovery reason under its existing
  fenced writer. There is no synthetic progress or workflow edge. Use
  `RetainCheckpoint` and give this finalization a sticky `recovery-unsettled`
  workspace disposition even after ACK. The existing keep-checkpoint inspection
  path can mark the tree `inspection-only`, which has different prune and discard
  rules. Any candidate branch data from the existing non-success result projection
  stays partial and confers no validated result, range handoff or cleanup right.
  On confirmed escalation return `HandledRunError` joined with the recovery
  cause. In ad hoc `ClassifyOutcome`, keep terminal refusal first and move
  the bare `ExternalEffectRecoveryError` check below the confirmed-terminal
  switch. In `settledDispatchError`, accept the joined typed cause when a
  matching `HandledRunError` accompanies a confirmed Escalate. Still validate
  other joined causes so unrelated infrastructure errors stay visible.
  Confirmed recovery returns `escalated` / 3, refused delivery returns
  `delivery_unconfirmed` / 8, and unsubmitted recovery returns
  `recovery_required` / 7 with retained locations. Confirmation wins later loss. `core/executor/run_finalizer.go:213`, `core/executor/run_finalizer.go:314`,
  `core/executor/run_finalizer.go:355`, `core/executor/run_finalizer.go:471`,
  `core/executor/workspace_disposition.go:59`, `core/worker/workflow_terminal_state.go:12`,
  `core/worker/workflow_terminal_state.go:46`, `core/executor/workspace_result.go:87`,
  `internal/daemon/dispatch/outcome.go:14`, `internal/daemon/dispatch/outcome.go:94`,
  `internal/cli/dispatch_output.go:329`.

### Bound work at the grant owner

**A protected execution has an expired, unsettled managed external-effect
attempt with evidence of engine entry, a recorded `ExternalEffectRecoveryError`,
or unreadable external-effect evidence.** The limit is zero automatic re-grants
after the first such attempt. Verified pre-entry evidence and no recorded
recovery error preserve expiry and requeue, subject to existing process, claim
and scheduler checks. Settled acquisitions follow their existing dispositions.
A proven non-managed observational profile keeps ordinary expiry requeue.

Bind the decision to the original provider, queue row, source, run,
`run_attempt` and lease generation. Capture the actual managed workspace kind
and original runtime locator, if known, in the grant transaction alongside
`process_drain_hold_required`.

The managed-kind fact is independent of process-drain policy. Today the
workspace profile label is stamped only when the drain policy holds unknown
evidence (`declaredWorkerWorkspaceIdentity` returns early otherwise), the store
consumes it only when the worker declared process drain, and managed and
temporary-directory workers share the lease-isolated profile. So the bundled
worker derives a separate managed-kind label from the actual provisioner
(managed worktree, temporary directory or project root) and stamps it on every
registration, whatever the drain policy. The local store records it on every
binding, outside the `processDrainDeclared` branch. This is a workspace fact
supplied to the local store, with no capability negotiation or change to the
worker admission contract. The store sees only the label. A binding without a
managed-kind label receives `evidence_required`, so it fails closed. Only a
label naming a proven non-managed kind (temporary directory or project root)
receives `out_of_scope`. This also holds temporary-directory grants from
pre-upgrade hosts whose evidence is missing, consistent with the hold rule. For pre-upgrade grants, use verified historical scope where
available. An unknown profile and inaccessible evidence cannot establish that
a legacy attempt is out of scope. Commit B tests a bundled worker that declares
no process drain: its managed grants still receive `evidence_required` and are
fenced on expiry.
`internal/cli/daemon_worker_workspace.go:243`,
`internal/cli/daemon_worker_workspace.go:244`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:233`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:236`,
`plugins/weft-local/internal/storage/sqlite/schema.go:242`,
`plugins/weft-local/internal/storage/sqlite/schema.go:244`,
`plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:24`.

| Evidence for the exact expired attempt | Decision |
| --- | --- |
| Validated post-invocation `unchanged` or `violation` record, or exact-grant process evidence of an engine launch | Hold. A completed observation establishes entry even when it found no ref change. |
| Recovery error recorded for this acquisition | Hold, including before engine entry. Preserve the bounded cause. |
| Exact-grant compatible `unstarted` record at ordinal zero, read after generation retirement under the record lock, with complete readable evidence, no recorded error and no contrary evidence of entry | Requeue under existing policy once the old writer is fenced as described below. Observed execution must persist `pending` before engine entry. |
| Provider-fenced decline before acknowledgement, or exact prepared grant the provider proves it never published | Requeue under existing policy. The provider has closed the admission path without admitting the old attempt. |
| Unresolved `pending`, or missing, unreadable, incomplete, unsupported, conflicting or inaccessible evidence | Hold and name the evidence gap. A pending marker precedes engine entry and alone cannot resolve it. |

An empty inventory or absent process row supplies no pre-entry proof. If
there is contrary evidence of entry or a recorded recovery cause, keep the
hold and its reason.

Read the existing managed workspace record and applicable manifest under their
identity and locking rules. Only exact-grant process launch evidence of actual
engine entry is positive. `launch_pending` and best-effort run-start events
are insufficient. When the live worker detects a typed recovery error, record
its bounded cause under the existing managed workspace record writer when
available. Use the same exact-grant liveness check under that lock before
writing the cause, so a late pre-entry error cannot change the evidence after
retirement. The writer emits `WorktreeRecordVersion` 6 with an optional
bounded `recovery_cause` and an optional `entry_closed` marker for legacy
retirement. Readers keep decoding versions 1 to 5 unchanged, without
either field, and tests pin each
historical version so existing records stay valid. A pre-upgrade binary that
reads a version 6 record reports `workspace record version unsupported` and
quarantines it rather than inferring ownership, which fails closed to recovery.
A test pins that downgrade behaviour so it is not mistaken for evidence loss. This is a local observation, so failure to record cannot block
the existing Escalate. A loser writes nothing. If the evidence needed to
establish a safe pre-entry state is unavailable, classify it as unreadable.
`core/executor/external_effect.go:163`, `core/executor/external_effect.go:180`,
`core/executor/external_effect.go:253`,
`core/executor/workspace_external_effect_record.go:28`,
`core/executor/workspace_external_effect_record.go:81`,
`core/executor/workspace_external_effect_manifest.go:56`,
`core/executor/workspace_worktree_record.go:17`,
`plugins/weft-local/internal/storage/sqlite/queue_process_recovery.go:153`.

#### Decline and exact-grant acknowledgement

The bundled provider handles `worker_ack` in `handleAck`, inside
`WithLeaseMutation` for the captured grant. It ensures the claim and calls
`BeginDispatchedWork`. That writes a durable, status-neutral `work` event
in `task_status_log.action_audit`, keyed by `run_entry = "pool:" + ExecutionID`.
The same event is written by the bound `daemon_lock` path, which admits work
before workflow execution even when the flat runner's Ack is absent. Replaying
the same entry can reuse the history event. The original write is
exact-grant-fenced, but the history entry is keyed by task and execution ID,
without the queue row and generation as history keys. Neither absence of that
event nor absence of a current completion lock proves an exact grant was
never admitted. Claim status and in-memory captures cannot supply this
negative proof either.
`plugins/weft-local/pluginserver/bridge_daemon_worker_reports.go:41`,
`plugins/weft-local/pluginserver/bridge_daemon_mutation.go:194`,
`plugins/weft-local/pluginserver/bridge_daemon_lock.go:128`,
`plugins/weft-local/pluginserver/bridge_daemon_lock.go:248`,
`plugins/weft-local/internal/service/task_lifecycle_service.go:31`,
`plugins/weft-local/internal/storage/sqlite/task_release_history.go:185`,
`plugins/weft-local/internal/storage/sqlite/tasks.go:145`,
`core/worker/run_once_body.go:14`, `core/executor/runtime.go:320`,
`internal/cli/daemon_worker.go:282`.

The registration fact is the reserved worker label
`worker_admission_contract=bound_lock_ack_v1`. It means the task-bearing
pool runner uses the bound `daemon_lock` before either run path and the
bound `worker_ack` in the flat runtime. Derive it in the CLI from the
actual backend and locker composition. In the worker startup that currently
calls `installWorkerTaskLocker`, select the locker against the same pinned
daemon owner as the leaser and Ack reporter. Stamp the label in the identity
passed to `NewWorkerLoop` only when that exact locker will be installed and
the bound reporter supplies Ack. Use that selected locker for the loop.
Strip any caller-supplied value before deriving the label. A missing daemon
provider, a trusted remote-operator path, a skipped locker or an unproven
split between the locker and grant owner leaves the label absent. The
existing registration carries the fact in `WorkerIdentity.Labels`.
`internal/cli/daemon_worker.go:128`, `internal/cli/daemon_worker.go:164`,
`internal/cli/daemon_worker.go:266`, `internal/cli/daemon_worker.go:786`,
`internal/cli/daemon_binding_wiring.go:21`,
`internal/cli/daemon_scheduler.go:273`,
`internal/cli/daemon_worker_plugin_backend.go:118`,
`core/worker/identity.go:18`, `core/worker/loop.go:221`,
`core/worker/run_once_pool.go:5`, `core/worker/run_once_guards.go:41`,
`core/worker/run_once_body.go:14`.

The bundled `handleRegister` accepts the exact label value as a fact of
its local worker composition. Store it in the immutable `workerBinding`
and its configured leaser before publication, independently of drain
policy. Include it in the unchanged-binding comparison and existing
re-registration fencing. Missing or unrecognised values still admit
ordinary registration without the proof. In `grantAdmission`, initialize
`task_queue.grant_acknowledgement_state` to `unacknowledged` only for a
task-bearing grant issued by that proven binding. Persist it in the same
update as the new generation. Every other grant starts `unknown`, including
historical grants, lockerless workflows and bare allocation without the
binding fact. Existing run-contract versions do not establish this fact.
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:29`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:129`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:184`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:230`,
`plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:32`,
`plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:67`.

Mark `acknowledged` in the same writer transaction as either successful
admission, including idempotent admission that reuses a work-history event.
Keep a committed acknowledgement through unlock, restart, renewal and rebind.
A cold rebind to an execution-capable binding without the proof must downgrade
`unacknowledged` to `unknown` in the fenced writer before returning authority.
Only issuance can initialize `unacknowledged`. A lost Ack response leaves
`acknowledged` if the transaction committed. A rollback leaves the prior
state. In particular, workflow completion-lock success counts even if the
worker never sent a separate Ack.
`plugins/weft-local/pluginserver/bridge_daemon_renewal.go:63`,
`plugins/weft-local/internal/storage/sqlite/task_completion_lock.go:307`,
`plugins/weft-local/internal/storage/sqlite/queue_resume.go:27`.

Correct only B's decline proof in `SQLiteTaskLeaser.DeclineLease`. Use
its exact token, generation, owner, source and bound run predicate in the
reserved writer. The same update expires the exact grant and may promote
`evidence_required` to `pre_entry_verified` only when the provider's
durable fact is `unacknowledged` for that grant and no contrary positive
evidence exists. Apply the same condition to internal pre-Ack
compensation that calls decline. A caller's assertion, an absent launch
row and an in-memory capture are insufficient. Ack and decline serialize on this writer. If
decline wins, the expired generation cannot acknowledge afterwards. If
acknowledgement wins, decline still expires the lease, but leaves
`evidence_required` for reconciliation. An unknown acknowledgement has the
same result. Existing holds, stale-decline refusal, exact tracking cleanup,
and the proven non-managed path keep their semantics.
`plugins/weft-local/pluginserver/bridge_daemon_renewal.go:91`,
`plugins/weft-local/internal/storage/sqlite/queue_renewal.go:97`,
`plugins/weft-local/internal/storage/sqlite/queue_authority.go:43`,
`plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:67`.

Keep B's separate never-published proof. The provider-owned
`ResolveUnpublishedPreparedLease` uses the retained pending-response latch
and exact expired-grant predicate. Its live result delivers the same grant;
its confirmed unpublished expiry can verify pre-entry and permit one fresh
attempt. An ordinary saved-grant check, an ambiguous response, or a missing
latch cannot stand in for proof. The same-process preparation path resolves
its latch before polling for replacement. If a concurrent recovery already
retired the row, match the original grant in the retirement facts and
serialize the unpublished proof there before any positive requeue. A
committed hold keeps its custody and cannot be lifted by a late latch.
`plugins/weft-local/pluginserver/bridge_daemon_lease_preparation.go:60`,
`plugins/weft-local/pluginserver/bridge_daemon_lease_preparation.go:123`,
`plugins/weft-local/pluginserver/bridge_daemon_lease_preparation.go:147`,
`plugins/weft-local/internal/storage/sqlite/queue_prepared.go:149`.

#### Fence the pending write at provider authority

In the shared managed invocation path, obtain a fresh exact-grant
`LeaseRenewer.RenewLease` confirmation using the existing bound
`worker_renew` method and payload for pool work. Ad hoc uses its existing
host-owned `Authority.RenewLease`. The bundled provider compares the token,
generation, ownership and supplied run facts under its reserved writer and
returns finite authority only after the renewal commits. A bootstrap
confirmation, cached heartbeat result or local loss check is insufficient.
`core/worker/lease_renewal_retry.go:125`,
`internal/cli/daemon_worker_renewal.go:18`,
`plugins/weft-local/pluginserver/bridge_daemon_renewal.go:19`,
`plugins/weft-local/internal/storage/sqlite/queue_renewal.go:45`,
`plugins/weft-local/internal/storage/sqlite/queue_authority.go:19`,
`internal/daemon/adhoclease/authority.go:192`.

Bind a local entry-check callback from the captured `LeaseHandle` to the
shared observer. Run it inside `updateEffectRecord`'s pending-write branch,
after validating the record and while holding the same acquisition-specific
record lock through the durable `pending` write. This puts flat, workflow
and retry invocations through one seam. A provider-backed managed invocation
without the bound check fails closed. The callback shares the existing
renewal controller's per-grant serialization, deadlines, reply validation and
asynchronous accepted-renewal observation. It needs an explicit fresh
confirmation result. The heartbeat controller can return nil for an abandoned
or transient attempt while old authority still lasts, so its error return
alone cannot admit entry. Honor cancellation and the monotonic deadline after
confirmation before writing, and honor loss before calling the engine.
Do not wait on the physical renewal recorder while holding the record lock.
`core/worker/run_once_capture.go:35`,
`core/worker/run_once_renewal.go:15`,
`core/worker/lease_renewal.go:152`,
`core/worker/lease_renewal.go:184`,
`core/worker/lease_renewal.go:255`,
`core/executor/workspace_external_effect_record.go:81`,
`core/executor/external_effect.go:163`,
`core/executor/external_effect.go:180`,
`core/executor/runtime.go:421`, `core/executor/runtime.go:461`,
`core/worker/workflow_retry.go:309`.

A matching refusal is loss of that lease. An unavailable, invalid or
unconfirmed reply cannot authorize entry. Bound any retry by the existing
deadline and classify exhausted uncertainty as renewal-unavailable lease loss,
without inferring that the provider retired the grant. Preserve already
observed loss and cancellation precedence. Return the loss before the
pending-writer error can become an `ExternalEffectRecoveryError`. There is no
engine invocation, terminal report or cleanup for that refusal. If the store
committed a renewal whose reply was lost, the owner waits for the actual
stored expiry before retirement. No new wire method, payload, capability
negotiation or terminal selection is needed for this entry check.

#### Allocation and custody in the existing hold owner

- Add a sibling `external_effect_recovery_state` column on `task_queue` next
  to `process_drain_hold_required`, with `out_of_scope`, `evidence_required`,
  `pre_entry_verified` and `held` values. Store the bounded hold reason and
  available origin on the same queue row. A verified pre-entry retry starts
  with fresh evidence for its new generation. Historical material keeps its
  original generation. Existing `worker_process_holds` rows still own process
  debt. Their schema requires unknown process evidence, so an external-effect
  hold on its own creates no process row or capacity debt.
  `plugins/weft-local/internal/storage/sqlite/schema.go:242`,
  `plugins/weft-local/internal/storage/sqlite/schema_migrations_v69_v70.go:29`,
  `plugins/weft-local/internal/storage/sqlite/schema_migrations_v69_v70.go:34`.
- Keep the `worker_process_holds` checks in `admissionCandidateSQL` and add
  the sibling conjunct
  `q.external_effect_recovery_state IN ('out_of_scope','pre_entry_verified')`
  for re-grants. A never-granted row can receive its first grant under the
  existing checks. Refuse both `held` and unreconciled `evidence_required`
  even on a pending row. Enforce this at the allocation writer.
  `plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:35`,
  `plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:79`.
- Extend `PreserveUnknownGrantDebt` and its shared implementation with the
  expired-attempt effect decision alongside the existing process hold. Expose
  the two decisions independently so existing process-only callers cannot read
  an effect hold as process debt. Run the effect path before the process-only
  `!required` and existing-hold early returns. The expiry sweep and scheduler
  recovery use the same retirement and classification owner. The sweep
  commits custody outside the allocation transaction so an empty poll cannot
  roll it back. Scheduler reconciliation does any required lock and evidence
  work before entering its reserved-writer requeue phase.
  `RecoverSchedulerPoolRun` checks the durable decision before changing the
  queue or retiring a lock or claim. A missing decision keeps the row
  fenced and defers settlement to the shared recovery path. Never wait for a
  record lock with a SQLite writer reserved. This avoids inverting the
  pending writer's record-lock-then-renew order.
  `plugins/weft-local/internal/storage/sqlite/queue_process_drains.go:366`,
  `plugins/weft-local/internal/storage/sqlite/queue_process_drains.go:450`,
  `plugins/weft-local/internal/storage/sqlite/queue_reap.go:132`,
  `plugins/weft-local/internal/storage/sqlite/scheduler_pool_recovery.go:74`,
  `plugins/weft-local/internal/storage/sqlite/scheduler_pool_recovery.go:99`.
- Apply the same decision to pending transitions and release paths. Decline
  can expire the exact grant under the acknowledgement rule. Process-capacity release, positive drain proof
  or lock retirement cannot clear the effect hold or requeue this execution.
  Cancellation may retire authority and retains the reason and material.
  Preserve the held row and its reason through ordinary maintenance.
  An operator can inspect the hold and authorize a successor with a new
  run identity under existing task and process rules. A same-admission retry
  cannot clear the hold.
  `plugins/weft-local/internal/storage/sqlite/queue_renewal.go:95`,
  `plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go:224`,
  `plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go:308`.

The owner retires an expired acquisition before reading evidence for
classification and committing the result.

1. **Retire.** Use a bounded lookup of the original source and runtime to
   locate the managed record lock. Match the verified origin captured at
   grant time to the local host scope before touching the locator. Reuse
   the native host scope captured at lease ingress and persisted with the
   exact grant. Match the canonical source, common directory and slot and
   take the worker's lock with `lockWorktreeRecordDirectory`. Never infer
   the origin from the current runtime or substitute a same-named local
   path for a foreign host. Any pre-retirement record headers used to
   locate a slot are hints only. Take the exact record lock before retirement
   on any path that could establish pre-entry. Otherwise a worker could
   pause after a successful renewal and write `pending` after the owner
   retired its generation. Under the reserved SQLite writer, reread the
   exact grant and its stored expiry. If renewal won and the grant is live,
   leave it live. If expiry won, preserve existing process custody for the
   original grant, then durably retire that generation. Record the original
   grant tuple and expiry alongside the retirement fence on the same queue
   row. Keep `evidence_required`, deny live authority for the retired
   generation and do not return the row to pending. The new generation is
   reserved for fencing until allocation. Process holds, completion locks
   and history still refer to the original attempt. A grant already at
   the largest generation has no newer generation to reserve. Retirement
   then durably commits `held` with reason `generation_exhausted` on the
   original tuple without advancing the generation, so renewal of that
   generation is refused because the row is held, and later polls skip
   the row without probing its locator again. The operator path is the
   ordinary hold path. A missing or
   inaccessible locator, unknown or foreign host scope, unavailable lock
   or lock timeout takes the
   unreadable-hold path. Use bounded reasons such as
   `runtime_locator_missing`, `runtime_locator_unavailable`,
   `runtime_origin_unverified`, `runtime_origin_mismatch`,
   `record_lock_unavailable` and `record_lock_timeout`. Take the lock
   under a child deadline before reserving the SQLite writer so a lock
   timeout still allows the owner to commit custody. Retire through the same
   expiry check and persist the gap with the retirement fence. This path can
   only finish held, including after restart. Retain any independently
   verified entry evidence or recorded recovery cause.
2. **Read after retirement.** With the record lock still held, reread and
   validate the exact original record and relevant manifest. Check durable
   exact-grant launch evidence independently. Any entry writer that renewed
   before retirement either finished its critical section before the owner
   took the lock or prevented the owner from using record-based pre-entry
   proof. A writer entering the critical section after retirement cannot
   renew the original generation. For compatible historical records whose
   writer predates the renewal check, close the existing record admission
   path before trusting `unstarted`. Under the same lock, set
   `inspection-only` with a sticky `entry_closed` marker in the version 6
   record. Leave the observation and manifests intact. The old reader
   refuses the version or, for a reader that knows the new format, the
   pending writer refuses the closed disposition when it revalidates
   readiness. The marker survives disposition updates and makes the
   closure ineligible for discard until the owner commits a decision; see
   the discard rule below. If the owner cannot validate and
   persist that closure, record the evidence gap and hold.
3. **Classify and write.** Apply the evidence table. At the write boundary
   recheck the retirement fence, original grant and expiry snapshot,
   evidence identity and any contrary exact-grant launch evidence. Hold
   the record lock through the positive decision so its proof cannot change.
   A changed or unavailable record yields the unreadable hold. Commit
   `held`, bounded reason, available origin and task history together, or
   commit `pre_entry_verified`. Only the latter can proceed through the
   existing process, claim and scheduler checks to requeue. Use the
   original grant for these checks and avoid a second retirement of the same
   generation. Cleanup and release paths must respect the durable fence
   before touching retained material or waiting for its record lock.

Crash before retirement leaves the old row fenced by `evidence_required`.
Crash after retirement or after reading and before the classification commit
leaves a retired, ineligible row with its original tuple. Resume the same
classification under the record lock and reread the evidence. If the legacy
closure already committed, verify it in place. A committed classification and
history entry are idempotent across restart and an empty poll. A store outage
at any step supplies no replacement authority. An unreadable hold is an
allocation decision and does not certify that a previously admitted process
stopped.
`plugins/weft-local/internal/storage/sqlite/queue_authority.go:99`,
`plugins/weft-local/internal/storage/sqlite/queue_worktree_prune.go:40`,
`plugins/weft-local/internal/storage/sqlite/scheduler_dispatch_reconcile.go:24`,
`plugins/weft-local/internal/storage/sqlite/scheduler_pool_recovery.go:21`,
`plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go:455`,
`plugins/weft-local/internal/storage/sqlite/queue_process_recovery.go:61`,
`internal/procidentity/process_host.go:63`,
`core/executor/workspace_worktree_lock.go:44`,
`core/executor/workspace_worktree_lock.go:51`,
`core/executor/workspace_readiness.go:68`.

The effect state follows these transitions.

| Event | `external_effect_recovery_state` |
| --- | --- |
| Row enqueued, never granted | `out_of_scope` (column default). No attempt exists, so the first grant proceeds under the existing checks. |
| Grant to a binding labelled managed, or with no managed-kind label | `evidence_required`, written in the grant transaction. |
| Grant to a binding labelled with a proven non-managed kind | `out_of_scope`. |
| Grant issued under the bound lock and Ack contract | Effect state follows the workspace kind. Record `unacknowledged` for a task-bearing grant. Other grants start `unknown`. |
| Ack or bound completion-lock admission on the exact grant | Unchanged. Record acknowledgement atomically with admission. |
| Exact decline with provider-fenced pre-Ack proof, or exact expired preparation proven never published | `pre_entry_verified` for an acquisition awaiting evidence, subject to the existing independent checks. |
| Exact decline after acknowledgement or with unknown acknowledgement | `evidence_required` stays fenced on expiry. A decline cannot erase a hold. |
| Retired generation awaiting evidence read or classification commit | `evidence_required`, with the retirement fence and original grant captured. No requeue or new grant yet. |
| Expiry reconciliation, evidence rule says hold | `held`, with the bounded reason. Allocation refuses it. |
| Expiry reconciliation after retirement, verified pre-entry with old entry closed | `pre_entry_verified`. Requeue under existing policy. |
| Re-grant of a `pre_entry_verified` row | `evidence_required` again, in the same grant transaction, for the new generation. |
| Confirmed recovery Escalate | `held`, keeping the cause. |
| Ordinary settled terminal outcome | Unchanged; the row settles through its existing disposition. |

`admissionCandidateSQL` selects expired leased rows directly, so the conjunct
also applies to them: an expired row in `evidence_required` is refused until
reconciliation moves it to `held` or `pre_entry_verified`.

The schema stays at 75. B's 74 to 75 step is unreleased, so C amends it in
place rather than adding a 75 to 76 step: C.1 adds the acknowledgement
state, and C.3 completes the retirement fence and original-grant tuple,
including the original expiry and available origin, in the same step.
Release one migration from main's schema 74 directly to 75, with no
numbering gap. This amends the earlier plan to bump to 76; the change is
recorded as a binding implementation note on this design's task. The
migration driver advances by the registered target. Each proof opens a
fresh store or the historical main fixture through the production opener.
The opener verifies the exact column definitions at 75 and refuses a
development store created by an earlier provisional 75 step, telling the
operator to move it aside and recreate it from those fixtures. The
released migration has no intermediate reclassification branch.
Existing rows migrate to
`out_of_scope` when never granted (`run_attempt` 0 and `lease_generation` 0)
or already settled. They migrate to `evidence_required` for every other row with a prior grant,
including rows already returned to pending and legacy rows whose `run_attempt`
is NULL but which carry `lease_generation` above 0 or a `leased_at` value.
The cutover classifier handles those rows before any replacement.
Acknowledgement starts `unknown` and retirement fields are empty until
reconciliation establishes the original grant and its fence. Preserve live
grants and settled rows. An older host's Ack cannot be inferred from absent
evidence at migration.
`plugins/weft-local/internal/storage/sqlite/schema.go:63`,
`plugins/weft-local/internal/storage/sqlite/schema_migrations.go:280`,
`plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:91`.

The lease lifecycle's crash recovery by expiry still ends lease authority.
Expiry triggers provider reconciliation. The scheduler still moves provably pre-entry and out-of-scope attempts to
pending when their other checks allow. It records an inspection hold before
any pending transition for protected attempts. At bundled cutover, use the same
classifier for prior grants, including previously issued attempts already
returned to pending. Seed reconciliation from durable grant history before
replacement allocation. If the last attempt's generation was retired, resolve
it from durable history and verify that the row cannot authorize the old
attempt. Unresolvable correlation is unreadable evidence.
Preserve a live exact grant's report authority. Missing or inaccessible runtime
inventory is itself unreadable evidence.
Record the gap without waiting for the inventory to return. Apply the positive
pre-entry rule to historical attempts with the same post-retirement read and
legacy writer closure described above.
[Scheduler queue settlement](../architecture/runner-contract.md#scheduler-queue-settlement).
[Lease lifecycle](../architecture/worker-lease-lifecycle.md#process-drain-capacity-ownership).

The bundled owner implements this protection. A fake can model it without
changing the fixed re-grant policy of the red-first reporting regression. Other providers keep their existing admission while the worker sends the
same report. Ad hoc retains one host-owned grant and its existing journal,
task-backed receipts and grant fencing.
`internal/daemon/dispatch/dispatch.go:477`,
`internal/daemon/dispatch/dispatch.go:484`,
`internal/daemon/adhoclease/operations.go:344`,
`plugins/weft-local/internal/service/task_adhoc.go:303`.
[ADR 0019](../adr/0019-execution-model-and-placement.md).
[ADR 0020](../adr/0020-run-identity-and-dispatch-placement.md).
[ADR 0021](../adr/0021-run-event-log-and-resume.md).

### Custody, renewal and failure modes

The worktree protects the index, uncommitted and untracked files, checked-out
state and managed acquisition metadata. The branch keeps committed work reachable.
Preserve both, plus the observation record, content-addressed manifests and any
checkpoint. Keep the independent recovery disposition even on a record whose
marker says `unchanged` if its manifest cannot be validated. Recovery performs
no cleanup, checkpoint deletion, branch mutation, publication, re-baselining,
reuse or remote repair. Preserve existing pending and violation barriers.
`core/executor/workspace_external_effect_record.go:11`,
`core/executor/workspace_external_effect_record.go:52`,
`core/executor/workspace_worktree_managed.go:236`, `core/executor/workspace_worktree_managed.go:380`,
`core/executor/workspace_external_effect_manifest.go:109`,
`plugins/weft-local/internal/storage/sqlite/queue_worktree_prune.go:40`,
`plugins/weft-local/internal/storage/sqlite/queue_worktree_prune.go:138`.

Keep discard and cleanup behind both the local record and the owning
authority. `InspectManagedWorktreeDiscard` accepts a ready
`inspection-only` record and `unstarted` counts as settled. Refuse
`entry_closed` or a nonempty `recovery_cause` before Git inspection, even
if all ordinary discard checks pass, with one exception: once the owning
provider has durably committed `pre_entry_verified` for that exact
original grant, a closed `unstarted` record with no recovery cause and its
branch become discardable and prunable. Verified pre-entry means no engine
entered, so the workspace holds no effect material to preserve. Without
that exception, every verified pre-entry requeue would leave one closed
worktree and branch that nothing could remove. An unresolved, held or
recorded-launch decision keeps the refusal. The recovery listing still
shows any retained `unstarted` worktree.

The proof travels with the worktree, because successor allocation clears
the queue row's original-grant tuple. The owner commits
`pre_entry_verified` together with a row in a dedicated pre-entry decision
table keyed by the exact original lease (execution, token and
generation). The table has no task foreign key, so the decision is
durable for taskless managed acquisitions and survives task deletion. Its
lifecycle is bounded: the row is deleted in the same transaction that
records the field below, or when the worktree is pruned or discarded, and
the reconciliation sweep deletes rows whose worktree no longer exists. The
table is added in place in the unreleased 74 to 75 step, and the opener
and restamp verifiers check it. Then, still
holding the record lock taken for the decision, it writes a sticky
owner-verified pre-entry field into the version 6 record, bound to the
record's own lease identity. Discard and prune accept the exception only
when that field equals the record's lease identity; a missing,
malformed or mismatched field keeps the refusal, and an older reader
quarantines the record. A crash or failed write between the decision
commit and the field write leaves the field absent, which refuses
discard, so the window is safe but must not leave the worktree stranded.
The reconciliation sweep and prune therefore revisit closed `unstarted`
records that lack the field: under the record lock they look up the
committed decision row for that exact lease identity and, if found,
write the field and delete the row; with no committed decision the record
stays refused. Recheck those sticky fields in the
locked removal path. When a bundled provider row owns the grant, its
unsettled or held effect state independently blocks removal under the
existing writer, using the original acquisition tuple across retirement.
An unavailable owner supplies no discard authority. The ad hoc discard
path keeps its existing matching grant, terminal and drain requirements.
`core/executor/workspace_worktree_recovery.go:129`,
`core/executor/workspace_external_effect_record.go:25`,
`core/executor/workspace_worktree_managed.go:359`,
`plugins/weft-local/internal/storage/sqlite/queue_worktree_prune.go:40`,
`internal/daemon/adhoclease/workspace_recovery_discard.go:188`.

Extend the existing read-only `workspace recovery-list --root <source>` projection
for both placements. Show origin, run and acquisition correlation, workspace ID,
branch, worktree, disposition and cause or unknown status. Read held rows from the bundled authority so
a hold appears even when the declared runtime is inaccessible. The held-row
lookup must be available before runtime enumeration. Put the bounded reason in
existing task history when the hold is committed and project the same reason in
the listing. Report which evidence could not be read.
Omit bearer tokens.
Enumerate every matching managed slot, including older generations. Surface stale
and quarantined material. Use the validated workspace slot and provider origin
inventory to correlate unreadable records where possible. Expose uncorrelated
slots and inaccessible hosts or volumes as unresolved inventory, without
inventing their provenance. The operator uses each origin's original source and
runtime for inspection. These entries are ineligible for reclaim and discard.
`core/executor/workspace_worktree_recovery.go:35`, `core/executor/workspace_worktree_recovery.go:62`,
`core/executor/workspace_worktree_recovery.go:219`,
`internal/cli/workspace_recovery.go:116`, `internal/cli/workspace_recovery.go:155`.
[Lease lifecycle](../architecture/worker-lease-lifecycle.md#managed-external-effect-evidence).

| Failure | Result |
| --- | --- |
| Preparation refuses before submit | Preserve the typed cause and preparation error, workspace and checkpoint. At expiry the bundled owner classifies the original attempt using the evidence rule. |
| Report refused, store unavailable or ACK lost | Keep the existing typed refusal or unsubmitted result and evidence. A committed report fences grants even if its ACK is lost. Without a commit, expiry drives evidence classification. A provider store outage supplies no replacement authority. |
| Lease loss before delivery | Stop effects, submit no stale report and leave the evidence intact. A confirmed receipt wins a later loss. |
| Entry renewal refused or unconfirmed | Stop before `pending` and before engine invocation. Return lease loss, retain evidence and leave settlement to the owner. |
| Restart after durable retirement and before classification | Resume using the saved original grant and retirement fence. The row remains ineligible throughout. |
| Evidence unavailable | The bundled owner records the unreadable-evidence hold and names the gap. Existing unproven process-drain holds also remain in force. |

Renew while establishing and freezing the decision. Use `LeaseHandle.Prepare`
to close ordinary effect and renewal admission, join the in-flight renewal, and
deliver within `TerminalDrainBudget` subject to confirmed authority. Keep the
existing process-drain measurement and hold rules. Recovery consumes no revision
and starts no automatic retry, feedback or rewind. This path has no second
revision-counter owner. `core/executor/revision_budget.go:15`.
`core/worker/run_once.go:141`, `core/worker/run_once.go:161`, `core/worker/lease_loss.go:462`,
`core/worker/lease_loss.go:619`,
`core/executor/run_finalizer.go:146`, `core/worker/workflow.go:193`.
[Lease lifecycle](../architecture/worker-lease-lifecycle.md#4-terminal-delivery).

## Implementation plan

The coordinator records updated review and an independent verdict for this
revision through `designs review` and `designs attest`.
[Design attestation](../architecture/local-design-attestation.md).

Land one design as separable commits that merge together. Split C into C.1,
C.2 and C.3. Record a red test before each corresponding production change.

| Commit | Red proof and independent green result |
| --- | --- |
| A. Finalizer selection and report | The unchanged fake expiry policy exposes the missing report on base. The same fake settles a single bound Escalate after the change. This proves terminal reporting independent of provider custody. Cover both runners, checkpoint retention, refusal and ad hoc output. |
| B. Grant eligibility fence | Seed an expired acquisition requiring effect classification. The old selection admits it. The amended predicate prevents replacement through direct allocation, including previously issued pending rows. Pre-entry-verified and non-managed fixtures exercise ordinary eligibility. Prove the guard even with no worker running. Register a bundled worker with no process-drain declaration and show its managed grant still receives `evidence_required` and is fenced on expiry. |
| C.1. Acknowledgement and decline | On B, decline of either an acknowledged managed grant or a workflow grant without the binding proof can verify pre-entry from an empty launch roster. Prove the corrected decline leaves both awaiting classification, while the registered pre-Ack and never-published controls still permit requeue. Test the acknowledgement columns through the production opener. |
| C.2. Core entry fence | Drive the shared observer against the existing renewal interface with a provider that refuses the original generation after retirement. The old observer can write `pending` despite the refusal scenario. Prove the new observer needs a fresh confirmation under the record lock and returns lease loss before the write, invocation or report. This proof uses a controlled provider and does not need C.3's classifier. |
| C.3. Retirement, classification and custody | Reproduce the missing durable decision and prove retirement precedes evidence reading. Reopen after an empty poll and after interrupted reconciliation to verify original-grant custody, pre-entry requeue and independent process capacity. Verify the complete released migration through the production opener, task history after cutover with missing inventory, the lock-timeout hold, and refusal to discard retained material. D verifies listing. |
| D. Recovery listing | Seed successive historical attempts and a hold with inaccessible runtime inventory. The base listing misses the held attempt or reason. The amended listing shows each known branch and worktree, and reports gaps even with no usable runtime. Reclaim and discard continue to refuse held evidence. |

C.1 through C.3 update the two architecture contracts alongside the implementation.

- [Runner contract](../architecture/runner-contract.md#scheduler-queue-settlement).
  Specify durable generation retirement, the locked read, and the
  classification commit before scheduler requeue. Document fresh exact
  renewal at the shared managed `pending` boundary under configured
  external-reference observations. Record changed assertions and their
  controls in the
  [test expectation change registry](../architecture/runner-contract.md#test-expectation-change-registry).
- [Worker lease lifecycle](../architecture/worker-lease-lifecycle.md).
  Record exact-grant acknowledgement, pre-Ack compensation and the
  never-published proof in the admission and acquisition rules. Add entry
  renewal, its refusal semantics and its record-lock ordering to the
  renewal and managed evidence rules. Update crash-by-expiry to describe
  retirement before evidence classification, restart from the saved tuple
  and independent effect and process holds.

The core change uses the existing renewal controller and one managed
pending-write seam. It needs a local callback wired through the captured
handle and a fresh-confirmation result in the controller. It does not add
a second renewer or a separate entry protocol. The wider changes are in
the bundled owner, where durable acknowledgement and crash-resumable
retirement change storage and scheduler settlement. Hosted parity remains
a separate handoff.

## Testing strategy

| Criterion | Proof |
| --- | --- |
| 1. Design and terminal report | Record review and independent attestation. Assert the bound report and reason through the wire decoder and settlement. Cover flat and workflow runners, pool and ad hoc, and bound checkpoint startup. Inject failures before invocation, after invocation and at result validation. Assert one Escalate, zero Complete/Fail, and retained evidence. Keep existing violation, check-unavailable and checkpoint escalation controls. |
| 2. Red first, no re-grant | Use the same fake provider on base and fix, with identical clocks, generation checks, and re-grant policy for expired unsettled executions. Inject a manifest-validation refusal via the real worker path. On base, the missing Escalate fails and advancing beyond expiry exposes the re-grant. With A, the same fake accepts exactly one Escalate. Repeated polls from another worker show zero replacements and one total provision. |
| 3. Repeated failure and inventory | Reproduce two historical grants of one execution with identical failures and retained material. Upgrade the bundled store, retire and classify the last expired grant, then test direct allocation and scheduler recovery after reopen. Assert zero third grants. D lists both attempts or explicitly shows the unresolved inventory. Separately inject the same fault on a newly protected run and prove the allocation bound without a committed report. Include the C.1, C.2 and C.3 proofs below. |
| 4. Operator reason | Assert the named external-effect cause in the escalation or status history. Check the listing for the recorded cause, entry evidence or unreadable-evidence reason. Verify origin and branch/worktree correlation, redaction, taskless output and ad hoc exit classifications. |
| 5. Verification | Run `make build`, full `make test` and every `test/e2e` package with the existing serialization settings. Run `make check` after build at the exact merge commit in a clean detached worktree and capture its own exit status. The open-source tests and fake-provider proof constitute acceptance. |

### Commit C.1 red tests

- **Decline.** Acknowledge a managed grant with process journaling disabled,
  then decline it. B incorrectly writes `pre_entry_verified` and admits a
  replacement. Assert `evidence_required` immediately after decline and
  no replacement under the existing allocation fence. Also acquire and
  decline a workflow grant from a binding without the bound locker and Ack
  fact. Assert `unknown` on that grant and `evidence_required` after
  decline, even with no launch rows. Pin the CLI declaration on the bound
  local composition and its absence for lockerless, remote and spoofed-label
  inputs. Cover Ack commit with a lost reply, workflow lock admission and
  unlock, restart, rebind with and without proof, unknown historical
  acknowledgement, and the opposite ordering where decline wins and the
  late Ack fails. A genuine pre-Ack decline
  and the exact unpublished preparation remain positive controls.

### Commit C.2 red tests

- **Entry.** Pause a managed invocation just before it takes the record
  lock, retire its grant in the provider fixture with no locally observed
  loss, then release it.
  On B the worker can write `pending` and enter. After C the bound renew
  refuses the original generation, leaving the record unchanged with no
  invocation, report or cleanup. Invert the barrier after a successful
  renewal but before the pending write. Assert the writer still owns the
  record lock until `pending` commits. C.3 composes this barrier with the
  owner's recheck of renewed expiry under SQLite.
  Exercise an unconfirmed renewal and a transient heartbeat result with no
  fresh acknowledgement. Use unchanged wire payloads. Cover the flat, workflow and
  retry callers of the shared observer.

### Commit C.3 red tests

- **Custody.** Crash after retirement and after reading before committing
  classification. Reopen through the production opener and verify the
  original grant tuple, no replacement during the gap, a single durable
  hold and history reason after an empty poll. Cover post-invocation and
  exact launch evidence, a recorded pre-entry recovery cause, unreadable
  legacy inventory, and successful verified pre-entry with no contrary
  evidence. Race an older pending writer against the compatibility closure.
  Verify independent process-capacity rules and the existing historical
  record decoders and downgrade quarantine.
- **Runtime lock.** Use the actual record writer lock for an expired,
  exact-grant `unstarted` record and hold it beyond the lookup deadline.
  An empty allocation poll must commit a `record_lock_timeout` hold and
  task history for the original grant without opening a replacement or
  changing the record. Reopen and release the lock, then assert the hold
  still fences the grant. Cover missing and inaccessible locators and a
  foreign origin whose path happens to exist locally.
- **Discard.** Use an otherwise eligible ready, settled
  `inspection-only` worktree. Assert refusal when it carries the closure
  marker, when it carries a recovery cause, and when a matching provider
  hold protects it without a local marker. Include the case where
  retirement closes the legacy writer and classification later holds.
  Assert the tree, branch and record survive and no removal occurs.
  Keep ordinary confirmed-terminal discard as a positive control.
- **Generation limit.** Drive a managed grant at the largest generation
  through expiry, retirement and reopen. Assert `held` with reason
  `generation_exhausted`, the generation unchanged, renewal refused and no
  second locator probe on the next poll.
- **Pre-entry discard.** Requeue the same execution through verified
  pre-entry several times and assert no closed `unstarted` worktrees or
  branches accumulate. Keep a control where an unverified closed record is
  still refused, and one where the field names a different lease.
- **Proof crash window.** Inject a failure after the decision commit and
  before the field write, reopen and sweep, and assert the field is
  written from the committed decision row, the row is deleted and the
  worktree becomes discardable. Cover a taskless managed acquisition. With
  no committed decision it stays refused. Repeat crash and recovery
  several times and assert the decision table does not grow.

### Commit B test expectations in C.1 and C.3

| Existing test and source | Expectation in C |
| --- | --- |
| `TestDaemonWorker_TerminalReleasePreservesForeignAcquisition/same_row_new_generation` in `plugins/weft-local/pluginserver/bridge_daemon_terminal_lock_release_test.go:242` | Change the acknowledged managed or unlabelled case to refuse replacement when proof is missing. Its fixture calls both completion lock and Ack before unlock and decline. Unlock does not erase admission. Add a proven non-managed twin for the original same-row successor and foreign-lock assertions. Keep the other arms. |
| `TestNativeDecisionWirePublicationAndIndependentHistory` in `plugins/weft-local/internal/storage/sqlite/decision_wire_publication_test.go:29` | Keep registered successor, publication and independent history assertions. The initial fixture grant is only prepared by `selectionFixture` and never acknowledged. Use the provider's exact pre-Ack compensation to return that fixture grant. `plugins/weft-local/internal/storage/sqlite/decision_selection_test.go:29`. |
| `TestWorkerBinding_DeclineExactGeneration` in `plugins/weft-local/pluginserver/bridge_daemon_worker_binding_test.go:978` | Keep exact tracking cleanup, successor and stale-decline assertions. Register the fixture with the bound-lock-and-Ack proof. `acquire` issues the grant without Ack or lock admission. Assert the pre-Ack fact before decline. `plugins/weft-local/pluginserver/bridge_daemon_worker_binding_characterization_test.go:140`. |
| `TestWorkerBinding_RejectedRedispatchCompensation_NoAttemptOrFailureAudit/decline_only` in `plugins/weft-local/pluginserver/bridge_daemon_worker_binding_test.go:786` | Keep the exact allowed changes, expiry and `pre_entry_verified`, with explicit provider-side pre-Ack proof for the direct fixture. Keep the complete row comparison, attempt and audit assertions. The existing task claim and unrelated checkpoint do not supply acknowledgement of this grant. Preserve `registered_ingress`. |
| `TestWorkerLeaseUnknownExpiryResolved` in `plugins/weft-local/pluginserver/bridge_daemon_lease_unknown_test.go:130` | Keep one fresh generation and attempt after confirmed expiry of a prepared result the provider never published. This uses the owned latch, independently of decline. |
| `TestExternalEffectAdmissionDeclineRecordsPreEntry` and `TestExternalEffectUndeliveredPreparedExpiry` in `plugins/weft-local/internal/storage/sqlite/queue_external_effect_transitions_test.go:12` | Give the decline positive control explicit pre-Ack proof and add acknowledged and unknown negatives. Keep the distinction between ordinary and never-published prepared expiry. |

B's allocation-bound tests still assert no replacement for unresolved
attempts. Where an assertion observes storage after C reconciliation,
expect the committed `held` state and the original generation in custody.
Before reconciliation retain the `evidence_required` assertions. Keep the
non-managed twins and the original allocation count assertions. The
`decline` arm of `TestWorkerBinding_RegisterAfterRelease` and the
`declined_unsettled_capture` arm of `TestWorkerBinding_HeldState` still
verify registration after lease expiry rather than pre-entry eligibility.

### Other contract tests

- Update `TestRunOnceExternalEffectRecoveryNoFallback`
  (`core/worker/run_once_external_effect_test.go:18`) and the
  `postcheck_unreadable` case of `TestRuntimeExternalEffectEveryInvocation`
  (`core/executor/runtime_external_effect_test.go:14`) to count one recovery
  escalation. Retain the report-refusal control.
- Update `TestWorkerLoop_ResumeManagedEffectCheckPrecedesPrune`
  (`core/worker/loop_resume_external_effect_order_test.go:76`) to assert a
  bound escalation and retained checkpoint. Preserve
  `TestWorkerLoop_ResumeManagedUnusableWorkspacePathIsCorrupted`
  (`core/worker/loop_resume_external_effect_order_test.go:42`) and test
  the retained-recovery and unknown bind-refusal cases.
- Extend `TestWorkspaceResultLateRecordingFailureRefusesCapture`
  (`core/worker/workspace_result_preservation_test.go:45`) and
  `TestRunOnceNoWorkflowResultRefusal` (`core/worker/run_once_test.go:130`)
  to count external-effect escalation. Preserve workspace-result-only refusal
  and successful reconciliation controls. Extend
  `TestExternalEffectOutcomeProjection`
  (`internal/daemon/dispatch/external_effect_outcome_test.go:11`) and
  `TestExternalEffectRetainedLocations`
  (`internal/cli/dispatch_external_effect_test.go:12`) with confirmed recovery.
- Keep the ordinary requeue expectations in
  `TestQueue_LeaseReissuesExpiredRowForInProgressTask`
  (`plugins/weft-local/internal/storage/sqlite/queue_reap_test.go:352`) and
  `TestQueue_ReclaimExpiredLease`
  (`plugins/weft-local/internal/storage/sqlite/queue_test.go:66`).
  Removing the bundled allocation predicate must fail the direct allocation
  assertion without a polling worker. Removing finalizer selection must
  separately fail the unchanged fake test. Verify real tree, branch, manifests
  and checkpoint after the existing prune, discard and startup paths.
  [Mistake-proofing](../architecture/mistake-proofing.md).
  [Verification guidance](../maintainer-guide.md#verification-traps).

## Risk assessment

- Unreadable evidence can hold a grant that stopped before entry. Verified
  pre-entry evidence preserves ordinary requeue. The reason and inventory
  gaps let the operator inspect the hold without inferring that any process died.
- A provider may accept the same Escalate wire shape and still requeue
  after an unavailable write. The bundled provider closes that interval
  under this design. Hosted rollout requires adoption at the grant owner.
- A provider ACK settles execution authority. Local retention still depends on
  the original storage surviving. Origin inventory and explicit unavailability
  make any resulting evidence gap visible.
- An open visit or task binding may refuse preparation. Preserve its existing
  authority checks. When delivery cannot occur, the bundled evidence rule
  determines expiry eligibility. Gate unavailability policy and workflow-state
  ownership remain with their existing owners. [ADR 0012](../adr/0012-runner-runtime-unavailable-policy.md).
  [ADR 0014](../adr/0014-task-status-is-a-hint-at-enqueue.md).

### Alternatives considered

- **Send the existing escalation only.** An outage, refusal or lost lease before
  commit still lets an expiry-based owner allocate a replacement.
- **Ordinary Fail or Fail followed by Escalate.** Fail selects an ordinary task
  failure and can enable cleanup. A second report violates terminal ownership.
- **Retry a fixed number of fresh worktrees or reuse the old one.** Fresh
  allocation can re-baseline an unknown effect. Reuse crosses workspace ownership
  and generation fences. A successor requires explicit operator authorization.
- **Renew indefinitely or use an expiring hold.** Renewal preserves an existing
  grant. Time establishes neither settled external effects nor process drain.
- **Use only the process hold or revision budget.** Proven drain can coexist
  with unknown effects. Revisions account for gate feedback within one lease.

### Hosted parity and other follow-ups

- **Hosted grant parity and cutover.** The hosted grant-service owner owns this
  follow-up. The coordinator relays the contract and the bundled and
  fake-provider proofs as soon as the client rollout is scheduled. Keep
  the interval before hosted cutover short. During that interval a
  confirmed recovery Escalate can end the grant, and an unconfirmed one
  still depends on the hosted allocation policy. Hosted verification,
  historical cutover and any capability negotiation belong to this
  follow-up.

  1. **Enforce the hold at allocation.** Give zero automatic re-grants to
     an expired, unsettled managed attempt with evidence of engine entry,
     a recorded recovery error or unreadable evidence. Requeue verified
     pre-entry and proven non-managed cases under the existing independent
     checks.
  2. **Persist exact-grant acknowledgement.** Start a grant unacknowledged
     only for a binding whose actual hosted admission path proves that a
     durable acknowledgement or equivalent server-side admission precedes
     engine entry. Commit that fact in the exact-grant writer. A decline
     preserves pre-entry eligibility only with that durable pre-Ack proof
     or equivalent provider-fenced compensation. Absent proof remains
     unknown. Apply the same rule to the hosted server-side path even
     when the host driver installs no locker.
  3. **Fence entry and retirement together.** Use the existing exact-grant
     renewal request for a fresh confirmation within the managed record
     writer's lock before `pending`. The hosted owner must reject renewal
     of retired generations. Retire the original expired generation
     before the authoritative evidence read and keep it ineligible until
     the decision commits. Positive pre-entry proof requires the same
     synchronization with the record writer or an equivalent fence that
     closes that writer. Missing, foreign or unlockable inventory holds.
  4. **Verify cutover at the owner.** Identify live and historical grants,
     including previously issued rows already pending. Preserve live
     authority and apply the same classifier to expired attempts. Prove
     that rejected or lost terminal writes cannot produce a replacement
     for held work, including after restart. Verify that missing inventory
     appears as held, verified pre-entry still requeues and operators can
     inspect the original reason.
  [Allocation rule](#bound-work-at-the-grant-owner).
- **Durable terminal preparation and replay.** A new nonterminal preparation
  operation, digest storage and replay rules belong to deferred recovery work.
  Existing escalation kinds, including `EXTERNAL_EFFECT_VIOLATION`,
  `EXTERNAL_EFFECT_CHECK_UNAVAILABLE` and checkpoint escalations, keep their
  existing checks and delivery.
  [Settled startup replay boundary](../architecture/runner-contract.md#settled-startup-replay-boundary).
- **Other unsettled runner outcomes.** Review expiry and operator-facing
  recovery for artifact, workspace-result and gate-evaluation recovery errors
  and refused terminal reports. [Base behaviour](#problem-analysis).
- **Retry after proof.** Reopening a held execution after new proof needs
  separate design and authorization. Existing verified pre-entry requeue and
  an explicitly authorized successor remain available under their own rules.
  [Grant-owner rule](#bound-work-at-the-grant-owner).
