# Runner terminal, retention and revision contract

## Status: implemented

The CONTRACT column below is now the runtime behaviour of both runners and their
production callers. Each rule has one owner in `core/executor`:

| Rule | Owner | Guard that fails on a second owner |
|---|---|---|
| Terminal reporting, outcome precedence, retention before cleanup | `RunFinalizer` with `TerminalOutcomeLatch` (`run_finalizer.go`, `run_finalizer_outcome.go`); `core/worker`'s `LeaseHandle` delegates its latch to it | `TestNoTerminalCallOutsideFinalizer` |
| Lease-wide revision budget | `RevisionBudget` (`revision_budget.go`) | `TestSingleRevisionBudgetOwner` |
| Gate-record persistence and recovery | `PersistGateEvaluation` (`gate_evaluation.go`) | `TestCoreRunnerAuditWritesUseSharedPersistence` |
| Lease-to-provisioning projection | `ProvisionOptsFromLease` (`provision_opts.go`) | `TestCoreProvisionOptsConstructorsUseSharedProjection` |

`go doc` on each owner states its contract. End-to-end proof that both runners
honour it over the real local worker: `test/e2e/runtime/refactorb`.

The **TODAY** columns are kept as history: they record the behaviour characterized
by `core/executor/runner_contract_test.go`, `core/worker/runner_contract_test.go`
and `internal/daemon/scheduler/runtime_dispatch_contract_test.go` before the change,
so a reader can see what each row changed and why the registry at the end lists
the assertions that moved. Do not read a TODAY cell as current behaviour.

Two user-visible consequences, worth knowing before you debug a task's status:
an engine or infrastructure failure now reports one Fail and leaves the task
`blocked` (R3); it no longer escalates. Revision-budget exhaustion reports one
Escalate (R4), and the budget is shared across every stage and automatic gate
rewind of one acquisition.

`RunnerRuntime` executes a flat gate set; `WorkflowRunner` interprets a plugin
workflow. This boundary does not add workflow concepts to the flat runner or change
placement. [ADR 0019](../adr/0019-execution-model-and-placement.md) governs the
future shared workflow execution path; the scheduler's current flat path remains
transitional. See also [executor run outcomes](executor-run-outcomes.md),
[worker lease lifecycle](worker-lease-lifecycle.md), and
[ADR 0012](../adr/0012-runner-runtime-unavailable-policy.md).

## Reading the matrix

C, F and E mean provider `Complete`, `Fail` and `Escalate`, respectively. A report
is confirmed only when its operation returns nil. An error can mean a remote write
committed without usable acknowledgment; a call trace and a commit trace are
separate observations. Informational scheduler events are not provider reports.

A provider may internally replay certified, uncommitted contention without
making another runner report. The local provider permits only numeric busy
codes 5 and 261 before COMMIT entry, with a successful handler-owned rollback
for body failures and no independent effect from an excluded callback. It
repeats the authority fence and checks current root registration and explicit
loss against the original capture before extra attempts and callback admission.
The retry campaign bounds starts and backoffs without resetting callback or
terminal permission. Its native-call exposure has bounded multiplicity, not a
new physical completion deadline. Returned uncertainty still prohibits same-run
retry or fallback through RunFinalizer; COMMIT errors are never internally
replayed. This changes neither the single finalizer nor the meaning of nil.

Progress remains status-neutral. A nonbusy failure retains its primary typed
cause and required acknowledgment, including when evidence or outer commit
fails. Diagnostic evidence may detach cancellation for its existing allowance,
but cannot outlive the inherited operation deadline. Pure eligible busy returns
to the provider transaction before recording failure evidence. A successful
replay acknowledges only the eventual committed mutation.

**Clear then clean** means attempt metered checkpoint deletion, confirm clearance,
then request workspace cleanup. A failed deletion or cleanup remains observable;
physical removal is not guaranteed. **Inspection retention** means keep workspace
and clear the execution-resume checkpoint after confirmed E, or after a confirmed F
that requires inspection. The managed failed-branch disposition below also
keeps the workspace when deletion eligibility is unproven. **Hold** means retain
existing valid checkpoint and available workspace, not create missing evidence.
An absent checkpoint store imposes no checkpoint deletion obligation.

TODAY distinguishes legacy provisioners from managed disposition/admission
adapters. CONTRACT applies uniformly. Source anchors below give repository paths
and symbols so they survive line-number drift.

## Outcome × runner matrix

| Row | RunnerRuntime TODAY | WorkflowRunner TODAY | CONTRACT both runners | Owner of the change |
|---|---|---|---|---|
| R1 — accepted completion | C once, nil through RunFinalizer; acknowledged aggregate passed audit precedes save and C for non-empty rosters. Empty rosters write no verdict row. Confirmed checkpoint clearance precedes cleanup for legacy and managed provisioners; failed clearance holds. Sources: `core/executor/runtime.go`, `RunnerRuntime.Run`; `core/executor/run_finalizer.go`, `Finalize`, `retain`. | Acknowledged per-gate passed audit before save and C once through RunFinalizer; nil. Confirmed checkpoint clearance precedes cleanup for managed and legacy provisioners; failed clearance holds both. Sources: `core/worker/workflow.go`, `runWithFinalizer`, `runWorkflow`; `core/executor/run_finalizer.go`, `retain`. | Required audit acknowledged, C once; latch confirmation; clear then clean, holding workspace if clearance fails. | Audit-row parity; run finalizer consolidation and workflow/caller migration. |
| R2 — handled failure | Timeout, progress acknowledgment failure and ineligible gate error select F only through RunFinalizer. Error audit precedes F; confirmed clearance precedes cleanup. Timeout and progress causes retain their types. Sources: `core/executor/run_finalizer.go`, `timeout`, `FinishRun`; `core/executor/runtime_unavailable.go`, `failGate`. | Declared failure, timeout and progress failure select F once through RunFinalizer. Generic gate error records audit and holds workspace/checkpoint for caller F through the same finalizer; cleanup follows confirmation and clearance. Sources: `core/worker/workflow.go`, `runWorkflow`; `core/worker/workflow_retry.go`, `reportWorkflowExecutionTimeout`, `handleWorkflowGateError`; `core/worker/loop.go`, `runTask`. | F once with existing reason classification; clear then clean only after confirmation. Preserve typed timeout and progress causes. | Run finalizer consolidation and workflow/caller migration. |
| R3 — ordinary infrastructure failure | Acknowledgment, provision (including partial allocation), engine and credential failure select F once without incidental E. Accepted F can clean after clearance and disposition; refused or uncertain F holds available evidence. Sources: `core/executor/runtime.go`, `Run`; `core/executor/run_finalizer.go`, `Finalize`, `retain`. | Factory, parse, engine and ordinary provision errors hold available evidence for caller F through the same finalizer. Partial provision selects F directly. Confirmed F follows the shared clearance and disposition checks. Refusal holds both. Sources: `core/worker/workflow.go`, `runWorkflow`; `core/worker/loop.go`, `runTask`. | Ordinary infrastructure failure selects F once. Requires acceptance and clearance for cleanup, subject to managed retention. | Run finalizer consolidation and workflow/caller migration. |
| R4 — revision budget exhaustion | Always-rejected work executes `1 + max(0, budget)` times, acknowledging an aggregate rejected audit before rerun or the sole E. Escalation count is reruns used, at most `max(0, budget)`. Workspace kept, checkpoint cleared when permitted. Sources: `core/executor/runtime.go`, `Run`, `escalateForHumanReview`; `core/executor/run_finalizer.go`, `retain`. | E only, workspace kept/checkpoint cleared. One lease-wide RevisionBudget charges admitted work reruns and auto-gate rewinds; forward stages and gate transport retries are free. Every rejection-driven rerun receives findings; escalation displays reruns used. Sources: `core/worker/workflow_retry.go`, `runWorkStage`, `handleBudgetExhaustion`; `core/worker/workflow.go`, `runWorkflow`. | E once ends acquisition, with inspection retention. Shared budget charges admitted rejection-driven reruns across all stages and auto rewinds; display is reruns used, at most the effective limit. | Run finalizer consolidation and workflow/caller migration; shared revision-budget owner. |
| R5 — explicit policy or human escalation | Human and policy escalation select E once, including the helper default reason; no further engine, gate, audit or report. Pure human initial revision count remains zero. Inspection retention follows accepted E. The default-helper test does not claim a production Run branch. Sources: `core/executor/runtime.go`, `escalateForHumanReview`; `core/executor/run_finalizer.go`, `Finalize`, `retain`. | Pure human, mixed rejection, weak-policy and state-handler select E once, end the acquisition and preserve workspace after confirmed checkpoint clearance. No later ordinary engine, gate, audit or report is admitted. Counts come from the lease-wide owner and display reruns used. Sources: `core/worker/workflow_retry.go`, `handleGateRejection`, `escalateGateViolations`; `core/worker/workflow.go`, `runWorkflow`; `core/worker/lease_loss.go`, `LeaseHandle.Prepare`. | E once is terminal, including mixed rejection: no later ordinary engine, gate, audit or report. Inspection retention follows accepted E; canonical display uses reruns used. | Run finalizer consolidation and workflow/caller migration; shared revision-budget owner for counts. |
| R6 — eligible unavailable, default policy | Acknowledged truthful aggregate unavailable audit, then E only; inspection retention. Flat policy is absent and resolves to default escalation. Sources: `core/executor/runtime_unavailable.go`, `handleUnavailableGate`, `unavailablePolicy`. | Acknowledged per-gate unavailable audit, then E only with inspection retention. Configured pass continues; configured fail returns ordinary error for caller F. Sources: `core/worker/workflow_unavailable.go`, `handleUnavailable`. | Preserve eligibility and default escalation from ADR 0012; required audit before terminal E and inspection retention. Preserve actual workflow binding choices. | Unchanged classification/retention; audit-row parity and finalizer migration preserve ordering. |
| R7 — refused or uncertain terminal delivery | One selected C/F/E attempt; refusal or uncertainty returns TerminalReportError, holds evidence and permits no fallback or same-run retry. Preparation refusal submits nothing. Repeated/concurrent finalization shares the first receipt. Sources: `core/executor/run_finalizer.go`, `Finalize`, `Stop`, `FinishRun`; `core/executor/terminal_report.go`, `TerminalReportError`. | One selected C/F/E attempt; refusal or uncertainty holds valid workspace/checkpoint evidence and forbids fallback or retry. Generic-error caller F uses the same finalizer and cleans only after confirmation. Sources: `core/executor/run_finalizer.go`, `Prepare`, `Finalize`, `FinishRun`; `core/worker/workflow.go`, `runWithFinalizer`; `core/worker/loop.go`, `runTaskBody`. | Submit the one selected operation at most once in the running finalizer. Uncertainty/refusal prohibits fallback, same-run retry and cleanup or valid checkpoint deletion. Same-report startup replay is separately permitted below. | Run finalizer consolidation and workflow/caller migration. |
| R8 — audit recovery | Missing/refused/uncertain recorder for non-empty-roster passed/rejected or existing error/unavailable paths: typed recovery, zero terminal calls, no advance/retry, hold. Sources: `core/executor/runtime_unavailable.go`, `handleUnavailableGate`; `core/executor/runtime.go`, `Run`. | Missing/refused recorder for passed, rejected, unavailable or error: typed recovery, zero terminal calls, no advance/retry, hold. Uncertain audit commit is not retried. Sources: `core/worker/workflow_unavailable.go`, `recordEvaluation`; `core/worker/workflow_retry.go`, `recordWorkflowGateEvaluation`, `handleWorkflowGateError`. | Every evaluated verdict requires acknowledged audit before checkpoint, advance, retry or disposition. On uncertainty stop and hold; no synthetic terminal fallback. | Audit-row parity; run finalizer consolidation and workflow/caller migration preserve suppression. |
| R9 — cancellation or ownership loss before confirmation | Cancellation before readiness and genuine preconfirmation ownership loss hold available workspace and valid checkpoint for all provisioners, with no terminal fallback. Authorized readiness permits only the existing bounded shutdown drain. Sources: `core/executor/run_finalizer.go`, `Check`, `Stop`; `core/executor/run_finalizer_outcome.go`, `TerminalOutcomeLatch`. | No report, existing valid checkpoint/workspace held; caller suppresses fallback. Sources: `core/worker/workflow.go`, `runWorkflow`; `core/worker/loop.go`, `runTask`; `core/worker/loop_lease_loss.go`, `runTask`. | Ownership loss never authorizes reporting or cleanup. Pre-preparation cancellation holds. Authorized preparation permits bounded shutdown drain, as described below. | Run finalizer consolidation and workflow/caller migration. |
| R10 — loss after accepted terminal report | The shared TerminalOutcomeLatch confirms once and preserves accepted completion, handled result or timeout over later loss. Late candidates are diagnostics, without observer publication, cancellation or permit release. Prior authoritative loss can still withhold cleanup. Sources: `core/executor/run_finalizer_outcome.go`, `Acknowledge`, `ObserveLoss`; `core/executor/run_finalizer.go`, `FinishRun`, `retain`. | The same per-lease TerminalOutcomeLatch confirms once; late loss is diagnostic, with no publication, cancellation, permit release or fallback. Finalizer retention still checks authority and checkpoint clearance. Sources: `core/executor/run_finalizer_outcome.go`, `Acknowledge`, `ObserveLoss`; `core/executor/run_finalizer.go`, `FinishRun`, `retain`; `core/worker/loop_lease_loss.go`, `runTask`. | One confirmation latch owns precedence. Late loss is diagnostic and grants no execution or new reporting. Cleanup still requires authority and checkpoint clearance. | Unchanged precedence; run finalizer consolidation and workflow/caller migration centralize its owner. |

Both runners now use RunFinalizer for bounded reporting and retention. Mixed
escalation ends the lease; accepted E clears the checkpoint and retains inspection
workspace. Ordinary standalone workflow errors retain available evidence until
the caller confirms its sole F through the same finalizer. Partial allocation
still selects F. Revision-budget ownership and display use the shared lease-wide owner.

## Terminal ownership, reporting contexts and retention

One acquisition selects **one logical terminal outcome**, and a running finalizer
submits its selected report at most once. Escalation always ends the acquisition.
A non-terminal notification would require a separately named operation; `Escalate`
is not that notification. Cancellation, ownership loss, audit recovery or refused
preparation can end execution without a submitted terminal report.

### Environment reports after a commit

In both pool and ad hoc workflows, a valid engine environment report selected
by the runner leads to one Fail even if the engine committed and exited zero.
On acceptance, weft-local blocks the task. No gate on that attempt's outgoing
transition runs. Earlier gate evidence stands and the usual failed-result
retention rules apply. A commit can contain partial work. Neither a clean tree
nor the report detail establishes that only verification remained. Continuing
could silently discard a genuine request to stop for a missing host prerequisite.

An implementing engine runs scoped checks for its changes. For sandbox-only
denials, describe the unavailable checks in ordinary output and finish normally
when the work is complete. This lets the runner evaluate the configured gates
outside the engine sandbox. The active verification policy determines test
selection. See `TestEnvironmentProblemAfterCommitSettlement` for both paths.

### Disposable tmpdir completion

Before either runner prepares Complete, the workspace result owner checks the
built-in tmpdir allocation against its provisioning baseline. A run from an
empty allocation may leave only covered entries. A clone excludes those entries
from its working-tree comparison and checks its Git index, refs, HEAD and reflogs
against the full Git baseline. Ignored and untracked files participate in the
checkout check. The workflow resolves an existing missing-gate-evidence
escalation before checking tmpdir completion. The check precedes
`RunFinalizer.Prepare` and any workflow success entry.

A validated artifact publish acknowledgment with a stored reference covers a
regular file at the collected path while its current SHA-256 matches the
collected digest. A later acknowledged publish for the same path replaces that
digest. It also covers directories that preparation created for that publish.
Pre-existing directories and undeclared files still participate in the check,
including entries inside covered directories. The check observes the workspace
without changing its outputs.

A proven clean allocation puts `no_workspace_result` in the completion summary
and the terminal event carries a null result reference with that reason. An
uncovered change or an unavailable check returns `WorkspaceResultRecoveryError`
through the existing finalizer hold. The worker submits no terminal report for
that refusal. A `patch_evidence` contract follows the same rule. Patch publication
is a separate task.

The finalizer still requires terminal acknowledgment and checkpoint clearance
before authorizing ordinary teardown. Tmpdir Cleanup repeats the same baseline
and coverage checks after a completion capture. A late change retains the
directory and surfaces a cleanup error without revising an acknowledged outcome.
The allocation witness is private to the built-in provisioner, so an external
provisioner can report `ModeTmpdir` and supply its own completion evidence.

### Validated no-change completion

A workflow gate can return an evaluated pass with `no_change_validated` for the
workspace result it inspected. The runner records the candidate after the gate
audit and successful gate sequence. A new work attempt or rewind clears it.
Complete carries `no_change: true` only when the final, reconciled result
matches the validated candidate. The same report carries the normal
`WorkspaceResultRef`.

Before terminal preparation, a present `ExecutionEvidence` object must match
the admitted run, execution and lease generation. Invalid evidence holds the
available recovery material without a terminal send. Preparation freezes the
evidence together with the result.

### Proven failure before the first engine launch

A trusted pre-launch failure with positive NotStarted evidence settles once as
ordinary Fail through the existing `RunFinalizer.Finalize`. The runners select a
neutral diagnostic using the shared
[runtime classifier](../../core/runfailure/classify.go), and retain the original
typed cause behind the handled outcome. Deterministic causes and transient
launch-local causes both use that terminal policy. Classification grants no
retry authority: no startup release/nack or retry capability is advertised.

This branch runs after authority, parent cancellation, execution timeout,
process-observation and external-effect checks. It requires the current
invocation's acknowledged launch nonce and frozen no-start proof, with known
drain and no earlier successful engine or effects. A helper's failure cannot
override a successful engine, and a prior invocation's proof cannot qualify a
later failure. Unproven and post-start errors, later-stage failures, lease loss
and admission refusals retain their existing disposition and retention rules.

CLI cancellation can suppress the event carrying a launch failure. The bounded
trusted collector preserves it independently, and the executor waits for the
invocation's drain barrier before selecting an outcome. This does not authorize
reporting after parent cancellation or lease loss. Wire method and field sets
are unchanged; neutral diagnostic values use the existing failure reason field.

RunFinalizer gives both runners and WorkerLoop fallback one owner for immutable
preparation, submission, acknowledgment precedence and retention. The caller
uses the workflow finalizer for ordinary-error fallback; it never creates a second
owner. TerminalOutcomeLatch is shared by every LeaseHandle caller. Runner policy chooses the outcome; workflow interpretation remains
in `core/worker`. Production callers must use that owner for generic fallback
rather than construct another report sequence. Match `TerminalReportError` before
context errors. Accepted `HandledRunError`/`ExecutionTimeoutError`, audit recovery,
lease loss and cancellation never authorize caller fallback. `State()` remains a
phase observation, not evidence of success.

Required audits and synchronous output acknowledgments precede preparation.
Preparation freezes payload and captured token/generation, stops and joins
ordinary work, and settles renewal through existing admission. Every terminal
submission, including standalone runners and caller fallback, must use
`TerminalDrainBudget`, defined in `core/executor/terminal_report.go`. Detach ordinary
run/shutdown
cancellation only after authorized preparation, retain context values, and respect
an earlier independent hard deadline or lease expiry. Ownership loss does not
gain authority through detachment. Before-preparation refusal submits zero reports.

Runtime C/F/E all use the existing TerminalDrainBudget window or an earlier
independent deadline, including standalone runs. RunFinalizer invokes the existing
TerminalAdmission.Prepare exactly once and publishes the attempted receipt;
prepared lease transport retains its join, renewal, capability and ledger rules.
The same TerminalOutcomeLatch instance is constructed by LeaseHandle and adopted
by RunFinalizer; lock order is controller → handle → outcome, and outcome methods
perform no external I/O. Completed receipts do not independently mask late local
cancellation: the owner decides it. Pending prepared delivery still defers local
shutdown, preserving the existing window.

Standalone WorkflowRunner and caller fallback now use the same bounded detached
delivery window. Final workflow entry/progress notifications use frozen readiness
without a second preparation. For a prepared workflow Complete with both
notifications, the phase starts before output drain and ends at the delivery
decision, before retention. Its deadline is the earliest of 15 seconds from
start, the independent parent deadline and confirmed lease expiry. Setup and
state entry share the first five seconds. Progress has at most five seconds
and must finish by second ten. The sole report has at most five seconds.
Time between calls counts against the phase. These deadlines require cooperative
cancellation by the reporter. Recovery and cleanup can finish later.

Foreground ad hoc dispatch logs each terminal write at INFO on stderr by
default. `duration_us` includes local adapter and receipt work. Where available,
`transport_us` measures the provider call including IPC. `gap_us` measures
time since the previous return. The phase summary includes `setup_us` and
`elapsed_us`. These observations grant no delivery authority.

A refused final notification may select its already
prepared failure alternative before submission; refused or unknown terminal
delivery cannot select another report. LeaseHandle rejects report lists other
than exactly one and refuses low-level Fail-to-Escalate continuation.
Sources: `core/executor/run_finalizer.go`, `deliver`; `core/executor/run_finalizer_outcome.go`,
`TerminalOutcomeLatch`; `core/worker/workflow_delivery.go`, `SelectTerminalNotificationFailure`;
`core/worker/lease_loss.go`, `LeaseHandle.Prepare`, `preparedDelivery.Bind`.

`TestNoTerminalCallOutsideFinalizer` scans production executor runtime files,
workflow files, loop.go, loop_lease_loss.go, workspace lease forwarding, lease
handle/renewal delegation and scheduler runtime_dispatch.go, including inactive
build tags. It rejects direct report selectors/method values, known cleanup and
reporting bypasses, independent precedence decisions and extra latch fields. It
pins delegated runTask result resolution, the heartbeat-to-loss winner chain and
both renewal acceptance reads. Dispatcher receipts are informational presentation,
not report or outcome authority. Positive and negative controls pin this lexical
and canonical-body reach; it does not claim arbitrary alias/data-flow analysis.

| Selected outcome / boundary | Required retention |
|---|---|
| Accepted C or ordinary F | Confirm checkpoint clearance before cleanup. Preserve delivery branches and apply the failed, undelivered, unmoved lease branch exception below. Hold the workspace when clearance fails. |
| Accepted taskless ad hoc dirty-result F | Keep the tree for inspection. A later explicit discard requires the original host's terminal and drain proof and a durable snapshot of the dirty checkout. |
| Accepted E | Clear execution-resume checkpoint; preserve workspace for inspection. Failed clearance leaves both. |
| Terminal refusal/uncertainty or preparation refusal | Hold valid checkpoint and available workspace; no secondary F/E. |
| Audit failure/uncertainty | Hold; no report, advance or ordinary retry. |
| Cancellation before preparation or ownership loss | Hold; no fallback report. |
| Late loss after confirmation | Preserve original outcome; perform only cleanup still authorized by retention rules. |

Inspection is not permission to execute again. Redispatch/resume needs independent
authorization. Use existing metered checkpoint helpers; do not bypass managed
worktree disposition or teardown verification. Expired/corrupt/no-token pruning
is the unusable-evidence exception, not post-refusal deletion permission. Earlier
status/progress acknowledgments are not rolled back by later audit recovery.

### Retention deadlines after confirmation

The prepared delivery deadline bounds final notifications and terminal submission,
including admission time. At the worker sink, `LeaseHandle.boundCall` and its
event-aware helper `boundEventCall` apply that deadline to calls carrying the
handle's prepared delivery. Once the shared `TerminalOutcomeLatch` confirms
Complete, Fail or Escalate, the helper omits that deadline for the three required
retention events below, provided the incoming context already has a deadline.
Unconfirmed calls, calls bound before confirmation, unbounded calls and other
event kinds keep the delivery limit. Binding preserves the incoming context's
earlier limits, acquisition identity and handle cancellation.

| Required event | Budget supplied by `RunFinalizer.retain` |
|---|---|
| `checkpoint_clear` | A fresh `TerminalDrainBudget` (5 s) from the start of checkpoint deletion. |
| `recovery_hold`, `workspace_disposition` | The remainder of one 30 s window starting on entry to retention. Deletion consumes part of this window. |

Retention does not renew the lease. Each owner must still authorize its effect
for the captured acquisition at the point of mutation. Where a live grant is
required, using both budgets in full requires authority through the later of
deletion start plus 5 s and retention entry plus 30 s. The windows overlap.
A shorter grant suffices if the writes finish sooner. Physical cleanup has its
own 30 s timeout and still requires authority, clearance and permitted disposition.

A late heartbeat loss is diagnostic under R10. If required authority expires
first, the provider must refuse the affected write. A refused deletion leaves
the checkpoint uncleared and blocks cleanup. The session records the failed
clearance. The finalizer preserves the workspace and requests a
`recovery-unsettled` hold where the recorder has independent authority for the
same acquisition. A recorded hold preserves the confirmed result. An absent
recorder provides no acknowledgment. A refused disposition leaves the workspace
intact and surfaces a `GateEvaluationRecoveryError` with its cause. No failure
here permits another terminal report or reverses an acknowledged deletion.

### Failed, undelivered, unmoved lease branch disposition

The built-in local managed provisioner applies the exception in
[ADR 0020](../adr/0020-run-identity-and-dispatch-placement.md#failed-undelivered-unmoved-lease-branches--normative)
to both ad hoc and pool runs. After snapshot handling, an acknowledged Fail and
checkpoint clearance, the shared finalizer can authorize removal of the run's
own lease branch if no work was delivered. A validated result or an attempted
artifact or stage-output write prevents removal. The provisioner rechecks the exact lease
record and external-effect evidence, looks for a snapshot marker, and verifies
that the checkout is clean and both HEAD and the direct ref remain at the base.
Branch and checkout reflog evidence of an intervening move keeps the ref.
It requires positive process-drain evidence for the entire run.

With the repository and record locks held, the provisioner removes the clean
worktree without force, verifies branch occupancy, and compare-deletes the ref
against the captured base OID. A changed ref survives. Unknown evidence keeps
the ref, and the recovery record describes retained or uncertain disposition.
Dispatch reports the disposition separately from the terminal outcome, and
`weft workspace recovery-list` exposes the durable retention reason. Delivered
and moved branches remain available for the operator removal path.
When an entry refusal reaches an acknowledged Fail before engine launch,
authorized tree cleanup may proceed. The run keeps the lease ref and reports
that no engine launched.

## Lease-wide revisions and separate retries

An adapter recipe can classify an ordinary nonzero engine exit as
`ENGINE_RATE_LIMITED` or `ENGINE_UNAUTHENTICATED`. Both runners settle that
acquisition with one Fail after their authority and execution checks. A
signalled exit or an unmatched exit under that recipe reports `ENGINE_CRASH`.
The rate-limit classification identifies a transient outcome eligible for
redispatch under the existing policy. The unauthenticated classification means
the engine has no usable provider credential, an operator configuration problem
that a redispatch without a login repeats. The pi recipe assigns it to a
provider `401:` or `403:` stream error and to pi's own line-leading refusal on
stderr to start without a credential (`internal/executor/pi/failure.go`); the
claude in-process recipe assigns it to a stream `authentication_failed` marker or
a `401`/`403` `api_error_status` (`internal/executor/claude/failure.go`). Only
the adapter recipe classifies engine output; the host never parses the retained
diagnostic text to select the typed terminal outcome.

The CLI executor masks both captured streams before selecting excerpts.
For `ENGINE_CRASH`, it includes the process exit status and the last few
stderr lines. Empty or warning-only stderr also admits a labelled stdout
excerpt. Other engine exits keep the redacted stderr tail. The finalizer
freezes the bounded message and its truncation flag in the diagnostic.
The Fail reason carries the same message through legacy reporters. An open stage
visit keeps the readable Fail reason within its 512-byte limit and stores the
4 KiB diagnostic separately in its termination message.

The effective revision limit is `max(0, lease.Contract.RevisionBudget)`. One lease
acquisition owns one `used` counter. Each forward work-stage first execution is
free, including later forward stages reached after a rewind. A rejection-driven
rerun requested by a work gate or a later auto gate requires `used < limit` and
consumes one credit when the additional engine execution is admitted. If another
rerun is needed without credit, select terminal `BUDGET_EXHAUSTED` E instead.

For one always-rejected stage, maximum engine executions are `1 + limit`, but
exhaustion displays `used = limit`. Zero/negative budget permits initial work and
acceptance; the first rejection requiring a rerun escalates with revision count
zero. Pure or mixed human escalation ends the acquisition immediately and spends
no subsequent revision credit. Auto rewinds must pass their rejection findings to
the rerun, just as work-gate rejections do.

`CompletionSummary.Revisions`, `RunResult.RevisionCount` and
`EscalationEvent.RevisionCount` project the same applicable `used` value.
Evaluation attempts remain one-based; forward execution count and local
`attempt_count` metadata are not displayed revisions. Gate transport retries and
transient engine transport retries retain their separate limits and do not spend
revision credits. Gate retry exhaustion follows unavailable eligibility/policy.
Unrelated timing and metrics fields need no invented values.

Both runners now use `core/executor.RevisionBudget` as the sole per-acquisition
owner. Runtime creates it with its run; Workflow creates it in its per-invocation
copy and carries it through work stages and later auto rewinds. Availability is
checked after acknowledged rejection and human-policy selection; usage changes
only when an extra engine execution is admitted after readiness and authority
checks. Pending feedback identifies the rerun even at local attempt zero after a
rewind. Gated and ungated rewind targets receive the findings. Forward work,
gate transport retries and transient engine transport retries remain uncharged.

Completion, escalation and runner-created dehydration counts read admitted reruns
used, while gate evaluation ordinals, stage progress and local `attempt_count`
metadata retain their separate meanings. The negotiated `RevisionBudget` event
field is retained verbatim; its nonnegative effective limit controls admission.
Progress announcing a planned next revision does not itself consume a credit.
`TestRevisionBudgetBothRunners`, `TestWorkflowAutoGateRevisionBudget` and
`TestWorkflowRevisionBudgetMultiStage` verify these paths. The auto-rewind test
reaches the later auto branch rather than substituting an adjacent work-stage gate.
`TestNoInlineRevisionAccounting` and `TestSingleRevisionBudgetOwner` scan production
core source, including inactive build tags, with positive/negative controls. Their
syntax checks cover canonical owner writes/construction and local counter/budget
comparisons with direct aliases; they do not claim arbitrary helper data flow.

Renewal keeps the same counter; a new acquisition starts a new one. Any saved
budget used for future engine continuation must carry limit and used bound to the
acquisition, validating `0 <= used <= limit` and identity. Do not reinterpret
legacy checkpoint `RetryCount` as revision usage: it represents retry metadata.
Current startup recovery is gate-only; legacy checkpoints may keep that recovery
without a revision budget. Engine continuation must not reset an unknown saved
budget. This document adds no checkpoint fields or resume behavior.

### WEAK_ENGINE on work gate rejection

After the audit is acknowledged and human policy has had first refusal,
both pool and ad hoc workflows consult the active daemon before spending
another revision. Only a scoped, echoed answer can escalate: the daemon provider
must declare the scoped omega capability, and its answer must echo the requested
project, model, effort and gate. Only a stable omega **strictly above** the runner's
threshold in such an answer ends the lease with `WEAK_ENGINE`. An unscoped,
legacy engine-only, missing, un-echoed or otherwise unusable answer leaves the
existing retry policy in control.

<!-- weft:generated id=engine-omega -->
Weft-local defaults to the last 30 days. A score is stable at 5 or more usable rejections. The default escalation threshold is 0.5.

An engine with no matching verdicts has this value before any selector echoes.

`{"omega":0,"stable":false,"sample_size":0,"pairs":0,"verdict_count":0,"first_attempt_count":0,"first_attempt_pass_rate":null}`
<!-- /weft:generated id=engine-omega -->

Weft-local reads committed gate evaluation receipts from task progress in
one snapshot, after the cutoff through the time of the query. This can include
the current rejection. Within the task's project, weft-local groups
by engine, model, effort and gate. The effective stage option `effort`
includes inherited settings. An unset option and older records without the
field form their own empty-effort group. No history is backfilled. An unknown
model uses the engine rollup across models and gates for the same effort.
A missing or mismatched effort echo for a named effort gives no signal. Missing task scope gives no local
signal. An exact group with too little evidence stays unstable.

Each rejected evaluation contributes a set of trimmed, lowercased violation
types, including distinct provider codes. Blank and unclassified types drop
out. Omega averages intersection size divided by union size across all
unordered pairs of nonempty sets, including revisions. `sample_size` counts
those sets. With fewer than two sets omega is zero. Below the stability floor
a measurable score is still returned with `stable=false`. The floor limits
the influence of a single matching pair. Multiple attempts can be correlated.

`first_attempt_pass_rate` divides evaluated passes by verdicts at recorded
gate attempt one, including rejections without usable types in the denominator.
It is null without first attempts. Errors, unavailable and not-applicable
outcomes contribute to neither metric.

## Provisioning projection and audit ordering

`core/executor/provision_opts.go`, `ProvisionOptsFromLease`, remains the sole
projection used by both `RunnerRuntime.Run` and `WorkflowRunner.runWorkflow`.
Preserve all current fields: `Lease.Token`, `Lease.Generation`, `Mode`, `RepoURL`,
`Branch`, `TaskID`, `WorkspaceURI`, `WorkspaceSHA256`, `PatchURI`, `PatchSHA256`.
`TaskID` is the existing opaque identifier field. Projection does not acquire or
validate authority. Worktree path, resume data, model and terminal discriminators
are not additional `ProvisionOpts` fields.

Both runners already forward the workspace digest and patch URI/digest. Earlier
claims of missing runtime patch fields or missing workflow workspace digest are
stale. Projection parity is an unchanged preservation obligation; no new builder
or field-addition repair is required.

Every evaluated verdict must be persisted and acknowledged before subsequent
advance, checkpoint, retry or terminal disposition. Workflow records the actual
per-gate edge and one-based attempt. Flat `RunGates` cannot attribute a failing
member or prove all names ran: for a non-empty roster it records one truthful aggregate passed/rejected row, as
already done for error/unavailable, with the actual gate→accept phases. Do not
fabricate per-name evaluations or placeholder edges. `core/executor/gate_evaluation.go`,
`PersistGateEvaluation`, is the shared synchronous persistence owner: missing or
unconfirmed delivery returns the existing `GateEvaluationRecoveryError`, preserving
evaluator and recorder causes without retry or secondary reporting. Each runner
supplies its own truthful metadata. Flat verdict persistence precedes history,
metrics and subsequent action; unavailable/pass continuation does not add a synthetic
passed row. Current orchestration sources: `core/executor/runtime_unavailable.go`, `handleUnavailableGate`;
`core/worker/workflow_unavailable.go`, `recordEvaluation`, `evaluationRecord`;
`core/worker/workflow_retry.go`, `recordWorkflowGateEvaluation`.

The flat verdict's optional reason comes from the first rejecting result in
execution order, or from the first evaluated result when all pass. The selected
reason may be empty. Individual `GateResult` values retain their own `Reason`,
and `RunResult.Reason` holds the selected reason. Both fields are strings with
JSON tag `reason,omitempty`. Both runners copy `RunResult.Reason` into the
audit record's optional `gate_reason` field. Schema version 2 adds optional
`effort`. Providers declaring `daemon:gate-evaluation-v2` receive version 2.
For a legacy provider, only an empty effort permits a version 1 projection.
A named effort requires an upgrade before the audit can be delivered. A workflow audit carries the reason for its bound
gate. Error and unavailable audits leave `GateReason` empty and keep their
separate diagnostic fields. See the [CLI and MCP output formats](daemon-stdio-protocol.md#dispatch-gate-lines-and-mcp-task-status).

An empty flat gate roster evaluates nothing and produces no aggregate verdict
row. Both production flat adapters initialize `Accepted=true`, then evaluate only
inside their `for _, name := range gateNames` loops; their empty-roster accept is
vacuous, not an evaluated verdict. Runtime continues its existing completion path
without requiring a verdict recorder. Non-empty rosters keep mandatory aggregate
acknowledgment. No placeholder name or service validation change is made.

## Settled startup replay boundary

For a full managed workflow with gate bindings, the workflow runner checks for
an acknowledged evaluated gate pass when it would otherwise select Complete.
The run carries accepted evidence from earlier stages across the final edge.
Both placements use this decision before preparing a final state entry or
terminal report. With zero evidence, the runner uses the existing escalation
path and finalizer with the reason `NO_EVALUATED_GATE_PASS`.

Workflow checkpoint stage data carries an invocation-wide evidence bit and a
format version. Resumed gates can contribute new evidence only after audit
acknowledgement. The worker checks the same condition before checkpoint
completion, whether the gate set was already settled or settles during
startup. It retains an ambiguous legacy workflow checkpoint for inspection.
Flat checkpoints still use their existing gate-only settlement path.

The operator accepts startup retry of the **same terminal report under the same
saved token**, on a later boot while the checkpoint is within its saved TTL. That
is replay of the same logical outcome, not selection of another outcome. Within
a running finalizer there is no retry after uncertainty/refusal and no secondary
Fail/Escalate. A refused report does not delete a valid checkpoint or extend TTL;
at expiry the checkpoint is escalated and, once that escalation is accepted, pruned
through the metered path.

`core/worker/loop_resume.go`, `processCheckpoint`, `resumeGateEvaluation` and
`cleanupCheckpoint`, implement today's gate-only replay. Characterization proves
refused Complete then later Complete under the same saved token without engine
execution; failed deletion after accepted Complete also leaves a replayable row.
Startup does not clean the retained workspace on accepted completion. A row is bound to
its saved acquisition before any report or delete: a malformed row without a complete
acquisition is retained and refused, and a bound row is pruned only after its
escalation is accepted.
The optional refusal hook may observe or stop polling, but gains no reporting or
deletion authority.

The operator assigns automatic recovery under a **new acquisition** to separate
work: a versioned recovery record carrying pending report kind, payload and
execution identity, a reviewed `CheckpointStore` contract expansion, and migration
of its store implementations. Strict at-most-once submission across crashes,
durable submission records and provider idempotency belong to that work. They are
outside the finalizer, audit and revision-budget changes specified here. Existing
`GateCheckpoint` lacks pending report kind/payload; retain that evidence limitation
rather than infer that every retained row authorizes completion. The accepted
startup replay neither promises durable deduplication nor authorizes new engine
work under an old checkpoint.

## Gate finding disputes

Of the worker's three host routes, only **`review`** can evaluate a dispute.
This includes both declared review gates and the active review fallback.
A **`local`** gate runs through `RunLocal`, and a **`gates`** gate receives
catalog evidence through `gates.evaluate`. Neither route accepts disputes.
The selected route of the acknowledged rejection governs both the retry
prompt and admission, including automatic rewinds. Provider identity alone
does not establish the route. Direct runners that do not report host routes
retain the existing dispute dispatch contract.

The runner strips a `<weft-gate-disputes>` block from completed engine
output before gate dispatch, preserves any adjacent no-change declaration,
and validates each finding reference against the acknowledged rejected
record (`<evaluation_id>/<one-based violation index>`). Invalid blocks and
stale references retain `DISPUTE_INVALID`.

For local and catalog rejections, the retry carries corrective findings
without dispute instructions or generated finding references. An unsolicited
valid block is refused with `DISPUTE_ROUTE_UNSUPPORTED`. The next ordinary
gate audit carries the diagnostic once, naming the route that cannot evaluate
disputes and identifying the original rejected gate and evaluation. There is
no delivery entry, dispute guard or dispute-driven escalation. The ordinary
verdict and revision budget still apply.

For a review rejection eligible for retry, the revision lease and
`RevisionInfo` carry finding references and the retry prompt includes
this instruction.

> If a finding is wrong, copy its `finding_ref` into one `<weft-gate-disputes>` block in your final output and explain why with exact file and line references. You may dispute a finding without changing the code.

The admitted batch belongs to the same run, acquisition, and `(from, to,
gate_name)` binding. The worker passes it alongside the artifact only for that
binding; the routed `review.evaluate` request carries an optional top-level
`disputes` array outside `input` and `project_data`. The neutral result may
carry `dispute_acknowledgements` (`dispute_id`, `reviewed_head`, `resolution`
`upheld|withdrawn`, and a bounded nonblank `reason`). Both the plugin result
decoder and the daemon protocol decoders require strict JSON and refuse
malformed or null acknowledgement members.

The invocation digest includes the canonical dispute request. Ordinary
evaluations retain the six-part coordinator-parity `GateInvocationID`;
dispute-bearing evaluations append `GateDisputeDigest` as a seventh hashed
part, and the checkpoint records the digest with the invocation. The artifact
fingerprint is unchanged; the dispute request participates in evaluation
identity, not in the artifact bytes.

Before a dispute-enabled rerun is dispatched, the checkpoint persists a
`GateDisputeGuard` with the source evaluation, binding, and exact dispute
batch. The guard is retained until the adjudication audit is acknowledged and
is cleared only by a subsequent checkpoint save. Startup replay that finds an
outstanding guard (including a submitted dispute whose evaluation has not
settled) retains the checkpoint for inspection and does not settle from saved
gate results. A persisted checkpoint containing an unsettled dispute block is
handled the same way.

Adjudication is acknowledgement-driven and fail-closed. The host checks each
acknowledgement against the requested finding references, the current request
and reviewed HEAD, the original serving provider, and the ordinary gate
identity. Unknown IDs, duplicates, wrong heads, skipped or unevaluated
replies, and a withdrawal paired with the exact original finding still present
in the returned violations supply no valid acknowledgement. Acknowledged
withdrawal removes only that objection; the ordinary verdict and all other
findings still govern advancement, and the audit records the withdrawn finding
with the provider's reason. An upheld or unevaluated blocking dispute
escalates once through `escalateForHumanReview` with the dispute IDs, audit
reference, and reviewed HEAD, without admitting another revision. An approval
reported without a valid acknowledgement is recorded as `passed=false` with
`error_class=DISPUTE_NOT_EVALUATED`; a real rejection stays a rejection, and an
unavailable evaluation remains unavailable with escalation as its action while
the dispute is open.

## Characterization test map

The two runner files are `core/executor/runner_contract_test.go` and
`core/worker/runner_contract_test.go`. Each matrix row has a distinct top-level
test per runner; variants include refusal and managed/legacy controls.

| Row | RunnerRuntime test | WorkflowRunner test |
|---|---|---|
| R1 | `TestRunnerContract_Runtime_AcceptedCompletion` | `TestRunnerContract_Workflow_AcceptedCompletion` |
| R2 | `TestRunnerContract_Runtime_HandledFailure` | `TestRunnerContract_Workflow_HandledFailure` |
| R3 | `TestRunnerContract_Runtime_InfrastructureFailure` | `TestRunnerContract_Workflow_InfrastructureFailure` |
| R4 | `TestRunnerContract_Runtime_BudgetEscalation` | `TestRunnerContract_Workflow_BudgetEscalation` |
| R5 | `TestRunnerContract_Runtime_PolicyEscalation` | `TestRunnerContract_Workflow_PolicyEscalation` |
| R6 | `TestRunnerContract_Runtime_UnavailableEscalation` | `TestRunnerContract_Workflow_UnavailableEscalation` |
| R7 | `TestRunnerContract_Runtime_UnconfirmedTerminal` | `TestRunnerContract_Workflow_UnconfirmedTerminal` |
| R8 | `TestRunnerContract_Runtime_AuditRecovery` | `TestRunnerContract_Workflow_AuditRecovery` |
| R9 | `TestRunnerContract_Runtime_PreconfirmationStop` | `TestRunnerContract_Workflow_PreconfirmationStop` |
| R10 | `TestRunnerContract_Runtime_ConfirmedThenLoss` | `TestRunnerContract_Workflow_ConfirmedThenLoss` |

| Supporting tests | Rows / assertions | Follow-up work |
|---|---|---|
| `TestRunnerContract_Runtime_ProvisioningProjection`; `TestRunnerContract_Workflow_ProvisioningProjection` | R1,R3: independent literal expectations for all provisioning inputs. | Unchanged projection parity. |
| `TestRunnerContract_Runtime_ReportContexts`; `TestRunnerContract_Workflow_ReportContexts` | R1–R7: current deadlines, preparation/frozen payload and authorized shutdown drain. | Both runners and fallback now share finalizer bounds; earlier independent deadlines and authorized shutdown controls are preserved. |
| `TestRunnerContract_Runtime_AuditOrdering`; `TestRunnerContract_Workflow_AuditOrdering` | R1,R4,R6,R8: audit acknowledgment before save, retry or disposition. | Flat passed/rejected aggregate audit is now acknowledged before action; workflow ordering unchanged. |
| `TestRunnerContract_Runtime_RetryAndRevisionCounts`; `TestRunnerContract_Workflow_RetryAndRevisionCounts` | R4–R6 as applicable: shared lease-wide usage, free transport retries and forward stages. | Shared revision-budget owner preserves free retry controls. |
| `TestRunnerContract_Workflow_AutoGateRewind` | R4: limit one permits two engine calls and three audits, injects auto-gate rejection findings, and selects budget exhaustion E. The iteration cap bounds a broken rewind path. | Shared revision-budget owner bounds rewinds and delivers feedback; forward stages remain uncharged. |

### Production callers and startup recovery

| Test / file | Rows and observation boundary | Follow-up work |
|---|---|---|
| `TestRunnerContract_Worker_RunTaskFallback`, `core/worker/runner_contract_test.go` | R2,R3,R7–R10: real `WorkerLoop.runTask` generic/factory F, bounded context, accepted cleanup, refused managed hold, legacy and managed material held before refused F; typed outcomes suppress fallback. | Fallback now shares the workflow finalizer and clears/cleans only after confirmation. |
| `TestRunnerContract_Worker_RunTaskRunnerParity`, same file | R1,R4–R10: actual flat/workflow selection, captured generation, terminal count and late-loss classification. | Both runner paths now share finalization and preserve admission/precedence. |
| `TestRunnerContract_Worker_StartupCheckpointRecovery`, same file | R7,R9: saved-token replay, retained RetryCount, deletion failure, expired unusable-row pruning. | Unchanged replay/pruning; durable new-acquisition recovery is separate. |
| `TestSchedulerProducer_NormalizationPins`, `TestSchedulerProducer_AuditRefusalStopsRun` in `plugins/weft-local/pluginserver` | Service→worker normalization, audit acknowledgment and refused-audit recovery, with the captured pre-conversion pins retained as review evidence. | One worker finalizer owns disposition. |
| `TestSchedulerProducer_WorkerOutcomeContract`, `plugins/weft-local/pluginserver/daemoncontract/scheduler_producer_obligations_test.go` | Terminal ownership, rejected delivery, evidence retention, session closure and durable capacity feedback. | Scheduler submits and reconciles; it never replays a worker report. |

Source callers are the shared core worker loop and run-once paths. The scheduler
producer calls Service pool submission/reconciliation, not RunnerRuntime. Legacy
scheduler event projection and its adapters have been deleted; informational
presentation never authorizes another provider report.

## Scheduler queue settlement

The producer submits through the single dispatch Service with pool placement.
Public frontier records are input; the provider owns selection/acquisition and
execution authority. Scheduler lease v2 acquire/resolve durably seals a reservation
as no-grant or records its exact grant, fencing requests delayed past resolution.
No unresolved reservation is retired from the capacity count on a missing reply.

The host journal counts outstanding reservations, queued submissions and leased
runs across daemon restart. Same-key acceptance uncertainty stays durable until a
provider receipt or expiry resolves it. Reconciliation runs before discovering new
frontier work, including on the first restart pass when a lease is already expired.
The producer continues servicing due recovery while its one owned preparation is
parked; shutdown cancels and joins that task under one cleanup ceiling.

The provider's transfer transaction attaches the captured occurrence to one
submission identity. A worker acquires the run, executes its selected workflow
and gates, and delivers one terminal disposition through RunFinalizer. The worker
terminal transaction appends scheduler feedback for that exact run/acquisition;
reconciliation retires only the matching active capacity association. Delayed
predecessor feedback cannot retire a successor reservation. Failed audit or unknown
terminal delivery never permits a second terminal reporter.

The bundled queue stamps an external-effect recovery state when it grants an
attempt. A previously issued attempt awaiting classification, or held for
inspection, is ineligible for another grant even if reconciliation has moved
its row to pending. Verified pre-entry and proven non-managed attempts retain
ordinary expiry eligibility, subject to the other grant checks.

Positive NotStarted pre-launch failures currently use the worker's existing
failure disposition, rather than the retired scheduler's immediate Nack/retry.
Accepted EXECUTION_TIMEOUT likewise follows pool semantics and retires capacity;
this conversion adds no all-origin unconfirmed-drain evidence contract.

Selection preparation renews its captured queue authority only until transfer or
its finite preparation bound. Worker renewal then owns execution authority. Typed
decoders and provider writer transactions fence lifecycle/progress effects at each
boundary; cancellation of a transport wait does not undo a delivered operation.
Unknown delivery remains reconciliation-owned, while known-unsent failures release
only their exact unused selection. There is no raw-stream observer, local executor
fan-in, detached attempt drain or scheduler-owned fallback report.

`weft scheduler start` obtains host-owned advisory locks before PID publication,
scope recomputation, dispatch or host timeout recovery. A root-local
`.weft/daemon.lock` serializes scheduler start/cleanup PID writes; local providers
also use `<canonical-selected-store>.scheduler.lock`, covering different roots
sharing one store. A second start receives a typed error naming the holder's PID
file and the contended lock. One root selecting different stores still permits
only one scheduler. The same prepared provider/store selection supplies the lock
key and runtime. Descriptors are close-on-exec and retained through drain, plugin
teardown and PID cleanup. Exit releases ownership; stale PID bytes do not prevent
reacquisition. `weft scheduler status` reports a stale PID and its path without
removing the file; the next admitted start replaces it while holding the root
lock. A stale status read cannot erase a successor's PID.
Lock and diagnostic-gate files are never unlinked by the host;
unsafe symlinks or changed held inodes refuse startup. Unsupported locking refuses
startup as well.

The captured physical store spelling is revalidated immediately before admission.
A previously missing leaf becoming a symlink to another store refuses startup
rather than changing the lock key. Store paths and physical parents must remain
stable through lazy opening and plugin replacement. Operators must quiesce holders
before changing that topology or replacing lock files; advisory locks cannot
continuously fence external pathname replacement. A provider without a local store
uses root exclusion only and must enforce single-scheduler ownership server-side
across roots and hosts. Durable provider acquisition records and the host admission journal, rather than
a fresh process-local lease map, reconcile predecessor occurrences.


See [worker lease lifecycle](worker-lease-lifecycle.md) and
[dispatch submission journal](dispatch-submission-journal.md) for receipt retention,
renewal/loss and the shared-clock preparation contract.

## Test expectation change registry

The characterization tests stay green at their original commit. Follow-up changes
replace their explicitly different TODAY assertions with contract verification,
keeping refusal, retention, authority and retry positive controls. Mandatory row
tests follow their matrix owners; supporting/caller tests follow the tables above.
Provisioning, eligible unavailable classification, valid startup replay and
already-shipped inspection retention remain preservation obligations.

The existing tests below also contain expectations that must change. Entries with
multiple owners change only the indicated sequence, count or retention assertion;
they are not permission to remove unrelated coverage.

| Existing test | Source file | Follow-up work / changed assertion |
|---|---|---|
| `TestPreparedLeaseRollbackPreservesGeneration`, `TestPreparedLeaseRollbackCannotRestoreOverSuccessor`, `TestPreparedLeaseStaleAcquisitionCannotChangeSuccessor`, `TestProviderAdmissionKeySavedGrant`, `TestQueueRenewalReanchorsAndFences`, `TestPoolAttemptIndependentFromGeneration` | Bundled SQLite storage tests | The expired fixture with missing effect evidence refuses the new grant. Per the external-effect recovery design’s “Commit B test expectations in C.1 and C.3”, the post-reconciliation assertions require `held` with the original generation in custody. The non-managed controls retain the original rollback, resume, renewal and successor assertions. |
| `TestCrashedHolderExpiresAndIssuesNextGeneration`, `TestDaemonWorker_LeaseExpiry_Reclaim`, `TestDaemonWorker_ReclaimFencePreservesQueueDisposition`, `TestDaemonWorker_SupersededHoldingGenerationReclaimsWithoutDoubleHolder`, `TestWorkerBinding_HeldState`, `TestWorkerBinding_RegisterAfterRelease`, `TestWorkerSessionBindingProtectsSuccessor` | Bundled worker binding and lock tests | Refuse automatic replacement of an expired managed or unclassified grant. A non-managed control still checks exact generation and successor ownership. The managed `regrant` and `reap` arms of `TestDaemonWorker_ReclaimFencePreservesQueueDisposition` retain the original grant and stop at one generation fence. The design says “Preserve the held row and its reason through ordinary maintenance.” Both non-managed arms retain the original terminal projection. |
| `TestSchedulerProducer_Restart`, `TestSchedulerProducer_UndecidedDelivery`, `TestWorkerPathConcurrencyComposed` | Bundled scheduler and worker tests | The external-effect recovery design’s “Allocation and custody in the existing hold owner” transition table commits `held` when expiry reconciliation cannot classify the grant as pre-entry. Restart preserves the task’s pre-recovery status and claimant, which can differ from the queue’s lease holder. The managed cancellation case keeps the task cancelled and preserves the original queue grant and hold reason through the reaper. Non-managed controls preserve expiry-based replacement, generation checks and ordinary cancellation terminalization. |
| `TestSchedulerProducer_HostRestart`, `TestSchedulerProducer_KilledWorkerRecovery`, `TestSchedulerProducer_BusyPreparationDoesNotBlockDueRecovery`, `TestSchedulerProducer_RunRecoversDuringPreparation`, `TestSchedulerProducer_ReconcileWriterBudget` | Bundled scheduler recovery tests | The external-effect recovery design’s “Allocation and custody in the existing hold owner” transition table takes unlabelled grants through `evidence_required` to `held` when expiry evidence is unreadable. Holds preserve the original grant and capacity, leave parked work alone, and bypass claim release. Non-managed controls preserve first-pass requeue, independent recovery while preparation is parked, and the release writer’s deadline. |
| `TestReleasedHoldAllowsExistingManagedWorkspace`, `TestReleasedUnknownHoldRefusesDedicatedWorkspaceAfterRestart`, `TestWorkerReleaseHoldLocalActorComesFromProcessCredentials` | Host CLI and bundled worker hold-release tests | Process release preserves the external-effect fence for a managed or unclassified original grant. Proven non-managed controls preserve workspace admission and the single retained successor. |
| `TestDaemonWorker_TerminalReleasePreservesForeignAcquisition/same_row_new_generation` | Bundled worker terminal lock tests | Declining after Ack leaves the managed grant awaiting classification. The non-managed twin still verifies same-row successor ownership and the stale report's inability to release its lock. |
| `TestQueue_ReclaimExpiredLease`, `TestQueueEngineExpiredCandidate` | `queue_test.go`, `queue_engines_test.go` in the bundled SQLite storage package | Use a proven non-managed allocation for the existing expiry and engine-routing assertions. `TestQueueExternalEffectRecoveryEligibility` covers the new refusal and pre-entry control. |
| `TestPoolRunIdentityCharacterization_RootRefusalAndStaleGrantFencing`, `TestPoolRunIdentityReproduction_AcquisitionAttemptIndependentOfGeneration` | `pool_run_identity_characterization_test.go`, `pool_run_identity_reproduction_test.go` in the enqueue package | The external-effect recovery design’s “Bound work at the grant owner” rule makes bindings without a managed-kind label fail closed. Under “Commit B test expectations in C.1 and C.3”, reconciliation commits `held` with the original generation in custody. The proven non-managed controls retain the successor, generation and fencing assertions. |
| `TestOpenSQLitePoolAdmissionMigration` and `TestSDLCSchemaAllowlist_ExactTableSet` | `pool_admission_migration_test.go` in the store opener package and `schema_allowlist_test.go` in the SQLite package | The external-effect recovery design adds recovery state, acknowledgement state, and the C.3 custody columns to `task_queue`. The fresh and upgraded column comparison includes them in migration order. The dedicated pre-entry decision table belongs to the queue owner and has an exact-grant key with no task foreign key. |
| `TestEffectRetirementSurvivesReopen` | `queue_effect_retirement_test.go` in bundled SQLite storage | The C.3 design’s “Classify and write” step commits `held` for the unreadable retired grant on the next poll. It now checks that decision and the original generation in custody. Before the poll it still checks `evidence_required` and exact retirement. |
| `TestWorkerExternalEffectRecoveryWithoutProcessDrain` | `bridge_daemon_worker_external_effect_test.go` in the bundled server | The C.3 design’s “Classify and write” step commits `held` with original-generation custody after the refused replacement. The initial state, independent process policy, and non-managed successor controls remain pinned. |
| `TestQueue_ExpiredUnknownDeliveryPreservesRecordedOutcome` | `queue_reap_test.go` in bundled SQLite storage | The design says “Cancellation may retire authority and retains the reason and material.” `TestQueue_ExpiredManagedCancellationRetainsCustody` covers the held acquisition. The explicitly non-managed fixture preserves all existing recorded-outcome terminalization assertions. |
| `TestUnifiedDispatchCapstone/native_short_lease_crashes/scheduler_hold_release` | `hold_release_test.go` in the unified dispatch capstone | The design’s evidence table and release rule (lines 199–205 and 437–439) hold a managed grant after engine entry even when process capacity is released. The managed arm checks an unchanged held row, `still_held` and zero successors. The dedicated non-managed predecessor retains `requeued` and exactly one successor. |
| `TestWorkerHardeningProviderCompanion` | `worker_hardening_companion_test.go` in the bundled server | An explicit temporary-directory kind preserves the original engine-free same-row and stale-renewal assertions. `TestDeclineRequiresGrantAdmissionProof/workflow_without_proof` covers the managed counterpart that stays fenced after decline. |
| `TestRunOnceExternalEffectRecoveryNoFallback`, `TestWorkspaceResultLateRecordingFailureRefusesCapture` | `core/worker/run_once_external_effect_test.go`, `core/worker/workspace_result_preservation_test.go` | The external-effect recovery design’s “One selection and finalizer” section requires one confirmed Escalate with reason `EXTERNAL_EFFECT_RECOVERY_REQUIRED` in the run-once recovery case and the result-preservation settlement phase. The violation and refusal controls retain their expectations, a refused recovery report keeps its cause, and the result-preservation capture phase still submits no report. |
| `TestRuntimeExternalEffectEveryInvocation` | `core/executor/runtime_external_effect_test.go` | External-effect recovery terminal: `postcheck_unreadable` expects one Escalate instead of none; no Complete, Fail or cleanup in any mode. |
| `TestWorkerManagedLeaseRecordIdentity` | `core/worker/workspace_lease_test.go` | Managed entry adds one fresh exact-grant renewal before the pending write. The record identity, anchor and inspection assertions remain. The non-managed control preserves the single admission renewal expectation. |
| `TestLegacyTerminalSequence_AckFailure` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Replace legacy F,E with one selected F or E. |
| `TestLegacyTerminalSequence_ProvisionFailure` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Replace legacy F,E with one selected F or E. |
| `TestLegacyTerminalSequence_EngineCrash` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Replace legacy F,E with one selected F or E. |
| `TestLegacyTerminalSequence_BudgetExhaustion` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Replace legacy F,E with one selected F or E. |
| `TestLegacyTerminalSequence_DefaultEscalationReason` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Replace legacy F,E with one selected F or E. |
| `TestRunnerRuntimeBudgetEventBuiltBeforeFail` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Freeze one selected operation rather than a legacy pair; keep payload immutability controls. |
| `TestRunnerRuntimeAllPayloadsBuiltBeforeAdmission` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Freeze one selected operation rather than a legacy pair; keep payload immutability controls. |
| `TestRunnerRuntimeEventOptionsAndMetadataFrozenBeforeFail` | `core/executor/runtime_terminal_preparation_test.go` | Run finalizer consolidation: Freeze one selected operation rather than a legacy pair; keep payload immutability controls. |
| `TestRunnerRuntime_Escalation_EngineCrashSkipsChecker` | `core/executor/runtime_gated_test.go` | Run finalizer consolidation: Engine crash uses ordinary F without incidental E; keep checker/history controls. |
| `TestEscalationIncludesHistory` | `core/executor/runtime_test.go` | Run finalizer consolidation; shared revision-budget owner: Remove incidental E on engine failure and project exhaustion count as used, preserving history (shared owner now implemented). |
| `TestRunnerRuntimeStateMachine` | `core/executor/runtime_test.go` | Run finalizer consolidation; shared revision-budget owner: Replace failure/budget pairs and budget+1 display; retain other state-machine controls. |
| `TestRevisionBudgetExhaustion` | `core/executor/runtime_test.go` | Run finalizer consolidation; shared revision-budget owner: Replace failure/budget pairs and budget+1 display; retain other state-machine controls. |
| `TestRuntimeConfirmedTerminalPrecedesCleanupLoss` | `core/executor/runtime_terminal_precedence_test.go` | Run finalizer consolidation: Remove the legacy pair; retain confirmed-outcome precedence over cleanup-time loss. |
| `TestRunnerRuntime_TransientRetry_ExhaustedRetries` | `core/executor/runtime_gated_test.go` | Run finalizer consolidation: Change only terminal pair after engine failure; keep transient retry eligibility and limits. |
| `TestRunnerRuntime_NonTransientError_NoRetry` | `core/executor/runtime_gated_test.go` | Run finalizer consolidation: Change only terminal pair after engine failure; keep transient retry eligibility and limits. |
| `TestRunnerRuntime_TransientRetry_BecomesNonTransient` | `core/executor/runtime_gated_test.go` | Run finalizer consolidation: Change only terminal pair after engine failure; keep transient retry eligibility and limits. |
| `TestWorkflowRunner_MixedViolations` | `core/worker/workflow_retry_test.go` | Workflow/caller migration; shared revision-budget owner: Escalation terminates the acquisition, including mixed rejection; prohibit continued work and use reruns-used display. |
| `TestWorkflowRunner_SingleEscalationPerAttempt` | `core/worker/workflow_runworkstage_characterization_test.go` | Workflow/caller migration; shared revision-budget owner: Escalation terminates the acquisition, including mixed rejection; prohibit continued work and use reruns-used display. |
| `TestWorkflowRunner_SingleEscalationPerAttempt_BudgetExhausted` | `core/worker/workflow_runworkstage_characterization_test.go` | Workflow/caller migration; shared revision-budget owner: Escalation terminates the acquisition, including mixed rejection; prohibit continued work and use reruns-used display. |
| `TestWorkflowGateErrorFailRefused` | `core/worker/workflow_audit_recovery_test.go` | Workflow/caller migration: Hold legacy workspace until fallback F is confirmed; refusal holds evidence. This also applies to unavailable policy=fail and other ordinary errors returned for caller F. |
| `TestTerminalDeliveryFailEscalateContinuation` | `core/worker/terminal_admission_test.go` | Workflow/caller migration replaces it with TestTerminalDeliveryRejectsReportContinuation: Prepare requires one report and no successor is allowed, preserving the authorized terminal shutdown drain. |
| `TestWorkerLegacyTerminalSequenceSurvivesShutdown` | `core/worker/terminal_legacy_delivery_test.go` | Runtime now uses one selected report while preserving authorized terminal shutdown drain. |
| Historical scheduler terminal-projection tests (retired) | Replaced by Service→worker outcome carriers | One finalizer, one provider disposition and linked scheduler feedback. |
| `TestWorkflowRunner_RevisionCountIsRerunsUsed` | `core/worker/workflow_runworkstage_characterization_test.go` | Shared revision-budget owner: Initial escalation displays zero reruns, not one-based attempt count. |
| `TestBudgetExhaustionFallbackUsesProcessState` | `core/worker/workflow_escalation_fallback_test.go` | Shared revision-budget owner: Adopt canonical used-count projection where applicable; preserve process-state fallback selection. |

`TestRuntimeOutcomeEvents` remains an informational projection test unless its
explicit reason or event payload changes; it does not authorize provider reporting.
Existing flat happy/rejection fixtures with non-empty rosters and without `GateEvaluationRecorder` need an
explicit recorder for mandatory aggregate verdict audits, not a bypass of audit
recovery. Existing mandatory workflow audits and provisioning parity stay intact.

Migration must also inventory callers and fixtures outside these packages, including
`internal/daemon/worker`, `internal/cli/workergates`, `internal/plugin/integration`,
`test/integration` and plugin-server runtime-gate tests. This characterization
baseline does not claim whole-repository integration verification.

## ADR disposition and scope

ADR 0012 remains the accepted record for unavailable eligibility/default disposition
and mandatory error audit. Its aggregate-verdict amendment now narrowly supersedes
the historical flat passed/rejected exclusion. Follow-up implementation must address
the other specific ADR 0012 passages below with
narrow supersessions or cross-references, preserving the historical record:

- **Non-gate terminal pairs.** Under “Decision → Replace the gate-error
  Fail-plus-Escalate pair”, non-gate failures “are outside this gate-error repair”.
  “What this does not establish” separately excludes “Changed behavior for
  existing RunnerRuntime non-gate Fail-plus-Escalate paths.” The amendment
  “audit ineligible gate errors” repeats that “non-gate failures are unchanged”.
  These statements are historical exclusions superseded for Runtime by the finalization amendment. CONTRACT R3
  selects ordinary F alone; R4 selects budget E alone; R5 removes the helper's
  default pair; R7 forbids secondary delivery. **Run finalizer consolidation**
  now supersedes all three exclusions for those selected operations;
  **workflow/caller migration** must cross-reference the adapted callers.
- **Flat passed/rejected audits.** Under “Amendment — audit ineligible gate
  errors”, “RunnerRuntime passed/rejected row creation is out of scope for this
  amendment”. The aggregate-verdict amendment supersedes that historical
  exclusion: TODAY and CONTRACT R1, R4 and R8 now require acknowledged aggregate
  passed/rejected audit before subsequent action. Truthful aggregate attribution
  remains unchanged; no per-name evaluations are invented.
- **Older human/budget cleanup.** Under “Decision → Replace the gate-error
  Fail-plus-Escalate pair”, “Existing RunnerRuntime budget/human-review cleanup
  remains unchanged”, followed by “only its new unavailable path gains
  preservation here”. That historical scope describes preservation as newly
  limited to unavailable escalation. Current behavior already preserves human
  and budget inspection workspaces, matching CONTRACT R4–R6. **Run finalizer
  consolidation** adds a current-behavior cross-reference here,
  preserving that retention rather than implementing it again.
- **Workflow cleanup before fallback.** Under “Amendment — audit ineligible
  gate errors”, “WorkflowRunner's generic-error cleanup precedes WorkerLoop
  fallback reporting on the base”. The workflow/caller finalization amendment now supersedes this legacy exception.
  CONTRACT R2, R3 and R7 require confirmation and checkpoint clearance before
  cleanup, including a refused fallback. **Workflow/caller migration** supersedes this ordering: standalone ordinary
  errors hold material; accepted caller F clears then cleans, and refusal holds.
- **Unchanged lifecycle ownership.** Under “Amendment — audit ineligible gate
  errors”, “No normalization, relocation of lifecycle ownership, added retry, or
  added escalation occurs.” This limits what that amendment changes; Both runners and caller fallback now use RunFinalizer; all handles
  delegate the single shared latch. CONTRACT R1–R10 centralizes terminal
  execution, confirmation and retention. **Run finalizer consolidation** and
  **workflow/caller migration** must narrowly supersede the no-relocation scope.
  Existing reason spellings, unavailable eligibility and the prohibitions on
  incidental escalation or uncertain-write retries remain intact.
- **Already-closed daemon recorder/projection gap.** Under “Decision → Recorder
  gap in the optional daemon pipeline”, the source “does **not** implement that
  recorder”; the dispatcher converts “**every** returned runtime error” to a
  FailedEvent described as “runtime cancelled”. “What this does not establish”
  also excludes “A recorder or recovery-event contract for daemon
  `gated_pipeline`.” This is a historical quotation; that scheduler mode is removed. The final paragraph of “Amendment — audit ineligible gate
  errors” already supersedes these statements: the recorder exists, typed
  recovery is recognized, and event draining does not replay provider reporting.
  Current production-caller tests support CONTRACT R6–R8. **Audit-row parity**
  and **workflow/caller migration** need only cross-reference that existing
  supersession and the caller tests; they must not recreate the recorder or
  treat informational events as terminal reports.
- **Historical logged delivery acknowledgment.** Under “Decision → Recorder
  gap in the optional daemon pipeline”, escalation uses “existing logged
  TaskSource delivery behavior” and “does not redesign its acknowledgement”.
  TODAY's terminal wrappers now expose unconfirmed delivery as
  `TerminalReportError`; CONTRACT R7 and R10 require refusal suppression and
  confirmation precedence. **Run finalizer consolidation** and
  **workflow/caller migration** must cross-reference current typed delivery
  behavior and its consolidated owner rather than restore log-only handling.

These updates do not supersede ADR 0012's unavailable classification/default,
actual workflow bindings, aggregate flat attribution, one-based evaluation
attempts, synchronous lease-less refusal, or separate startup-recovery boundary.

ADR 0019 governs execution placement and future workflow unification. This
document neither implements that unification nor claims that every current
dispatcher runs a workflow. No generic framework, new provisioning projection,
durable recovery record or provider idempotency mechanism is introduced here.

Workflow/caller migration replaces `TestWorkflowRunner_SingleEscalationPerAttempt`
and its budget variant with `TestWorkflowRunner_SingleEscalationPerLease` and
`TestWorkflowRunner_SingleEscalationPerLease_BudgetExhausted`. Their human-over-omega
and human-over-budget reason controls remain; no automatic revision follows E.
The low-level continuation test becomes `TestTerminalDeliveryRejectsReportContinuation`,
retaining readiness, shutdown, refusal, loss, expiry, original-deadline and receipt
controls while rejecting every successor report.

## Guarded single invocation and reporting

`worker.RunOnceExecutor.RunOnce` executes one resolved acquisition. `WorkerLoop.runTask` calls that same seam; standalone callers supply the lease, acquisition authority, renewal cadence and next stream sequence. Capture validates the supplied `RunBinding` before execution effects. The seam does not mint run identities or allocate attempts. Pool registration and polling remain outside it.

Both paths share the captured lease guard, finite renewal controller and expiry watch, process cancellation, acquisition-wide revision budget, `executor.RunFinalizer` and its existing `TerminalOutcomeLatch`. A pool owns retirement of its adopted handle; a standalone capture retires itself. `ResolveRunOutcome` preserves the finalizer's confirmed outcome. A visible loss cancels execution and forbids ordinary writes; permit release and observer publication finish at the existing observation/retirement join, not merely when a loss first becomes readable.

Under configured external-reference observation, flat, workflow and retry
invocations share the managed `pending` writer. Before each write, the captured
lease must obtain fresh renewal confirmation for its exact grant while the
writer holds the acquisition's record lock. Refusal or lack of confirmation
ends the invocation as lease loss before engine entry, terminal reporting or
workspace cleanup.

A true absence of `TaskLease.Workflow` selects `RunnerRuntime` inside these same guards. Configured or invalid workflows cannot downgrade to that branch. Managed flat gates require a configured metadata builder (`RunOnceConfig.Workflow`); this builder does not select workflow execution. Missing builders or managed workspace evidence return `WorkspaceResultRecoveryError` before an evaluator or provider-error policy runs. An empty gate roster evaluates nothing and writes no gate audit.

All run reports use the invocation's `executor.EventSink` through `RunEventSession`: lease/state acknowledgments, progress, gate evaluations, terminal outcomes, checkpoint writes, workspace dispositions, output and informational metrics. The legacy adapter forwards only to capabilities actually configured on today's reporters; it does not claim durable journal persistence. Public envelopes carry the supplied run ID, acquisition attempt and lease generation; the bearer token stays in the private captured binding. Required delivery errors are typed and prevent further workflow effects. Best-effort errors are logged and disclosed without stopping the run. Required reporting and terminal drain preempt diagnostic delivery; output is bounded by the smaller of `OutputFlushInterval` and `TerminalDrainBudget`.

Each admitted invocation records its own start after usable provisioning/readiness and before the first engine or gate effect. Placement and dispatch-to-start latency use the supplied admission facts and that invocation start; there is no reconstructed original start across acquisitions. Successful managed flat and workflow runs strictly capture a reachable named retained result before preparing the sole terminal report. The payload carries `result_reference`; an explicitly observational non-workspace result carries `no_workspace_result`. Gate snapshots do not waive terminal capture. Durable event storage and event-log resume remain deferred under [ADR 0021](../adr/0021-run-event-log-and-resume.md).

### Declared-output failure retention and disk inventory

An artifact attempt that produced files, or whose declared slots cannot safely be
proven absent, keeps its workspace after failure/timeout under a sticky
`recovery-unsettled` hold. RunFinalizer remains the sole terminal and retention
owner. Failure never invokes publication; confirmed failure/checkpoint clearance
does not release these files. No-declaration and provably absent-output failures
keep ordinary cleanup. Existing uncertain delivery, loss and audit protections
remain stronger barriers. The terminal `artifact_recovery` descriptor names the
unvalidated files and exact operator command vectors beside the retained Git
branch reference. It confers no approval or automatic range-resume permission.

```bash
weft workspace recovery-list --root /absolute/source
weft workspace recovery-reclaim WORKSPACE --root /absolute/source --expected-record DIGEST --discard
weft workspace recovery-discard WORKSPACE --root /absolute/source --expected-record DIGEST --reason 'Inspection complete'
```

Select the original runtime pool, including its `WEFT_RUNTIME_DIR` override. List
returns JSON with root, workspace/run/stage, record digest, age, allocated bytes,
`size_complete` and `reclaimable`. The 10-second, entry-bounded, no-follow scan never
claims a partial size as a total; shared external Git objects are not counted.
Unknown stage evidence is explicit. Pool and unknown entries are not reclaimable
through this ad hoc surface. Discovery may quarantine invalid metadata in place.

Reclaim requires explicit discard and a matching record digest. It reuses the host
ad hoc effect gate, retired-grant check and recovery-ready checks, refuses live,
pool, unknown, non-held, changed and unresolved entries, and calls checked exact
tree removal followed by metadata finalization with a 30-second deadline. Native
task attachments must be closed; discarding files cannot release another owner's
reservation. Branch and sibling roots survive. Reclaim does not mint a grant,
replay a report, advance lifecycle or mark anything cleanup-ready. On record
changes, refresh the list; on incomplete removal inspect/retry retained metadata.
There is no TTL-based automatic destruction. Pool support is follow-up work.

For an `inspection-only` entry, use `recovery-discard` with its full workspace
ID, current record digest, and a reason. List and reclaim display
`inspection-only: use weft workspace recovery-discard for eligible ad hoc workspaces`.
The terminal-receipt route requires the original host's retired ad hoc grant,
its confirmed terminal receipt, independent execution drain and closed
attachments. A task-backed run also needs the provider's accepted terminal
receipt. Unresolved effects, retained checkpoint or artifact evidence, and locked
or mismatched worktrees remain held. Unsettled records can use the dirty-result
receipt described below, the settled-binding disposition or the empty failed
checkout rule.

For a `recovery-unsettled` checkout after an ordinary confirmed ad hoc Fail,
look for `discardable: true` in `recovery-list`. Discard requires complete
workspace inventory, verified unchanged external effects and a joined and
drained execution. The checkout and direct lease branch must remain at the
recorded base with no evidence of prior movement. Staged, unstaged, untracked
and ignored files with changes block this route. Partial disk size estimates
do not determine eligibility.

Even a one-line README edit counts as work. Inspect and preserve it outside
the workspace, verify the copy and restore only that file if you decide to
give up the local edit. List again and use the current digest only if discard
is offered. Keep external writers stopped throughout removal. Weft rechecks
the checkout under its locks and removes the worktree without force.
The audit records the base commit and joined launch count in
`empty_unsettled`. The branch survives.

The explicit discard records a local operator audit in the source's
`.weft/daemon.db` before checked Git removal. It prints the operation ID and
returns a receipt after confirming tree removal and finishing metadata
cleanup. The retained branch remains available. If removal is uncertain,
follow the diagnostic's `recovery-list` command to inspect the record. If the
audit is confirmed with metadata pending, repeat the exact command printed
in the diagnostic to finish only that metadata. An exact retry after completion
reads the original receipt. Discard has no automatic or TTL trigger.

#### Removing a completed ad hoc result branch

The operator integrates the result and then previews `weft workspace result-branch`
using the original `--root`, dispatch `--run-id` and a full `--integration-target`
ref in that repository. Use the original runtime pool. A successful preview
identifies the lease tip, any marked snapshot commit, the raw target OID and the
peeled target commit. Invoke the same command with `--remove`, `--expected-tip`
and `--expected-target` from the preview to compare-delete the lease branch. The
effect requires a confirmed completed run, a retired and drained acquisition,
the absence of its managed slot and any checkout using the branch, and the
exact tip's ancestry in the target. An active stage-range handoff needs the
original ref even when another ref pins its commits, so every retained handoff
blocks removal. The Git transaction verifies the target and deletes the exact
lease ref together. The original run receipt remains available.

Use a local branch or tag that preserves the full tip. A squash or cherry-pick
alone generally fails the ancestry check. After confirming integration, keep
the branch or pin the exact history with a durable local tag such as
`refs/tags/weft-integrated/<workspace-id>` and use that tag as the target. The
operator excludes concurrent external Git checkout or rebase of the lease ref
while requesting removal. Weft serializes its own worktree writers.

`retention="cleanup-ready"` is a pre-cleanup disposition event. Acknowledgement
confirms the disposition, and the worktree may already be gone by the time the
line is read. Workspace recovery and result branch removal use separate commands.

#### Workspace removal after binding settlement

A ready retained workspace without a terminal operation can qualify for
explicit removal through the settled-binding disposition. The workspace must
match the exact historical grant. Reclaim accepts a `recovery-unsettled` record.
Discard accepts `recovery-unsettled` and `inspection-only` records.

1. The task binding is closed and its guard is absent.
2. The binding's deterministic `recover_task_binding` audit is confirmed and has
   a valid receipt for the exact grant.
3. Every grant of the run is retired.
4. Every drain of the run is resolved. An unknown drain requires a confirmed
   recovery observation naming its exact lease and execution.
5. The target lease's operations and issued references are resolved.

The confirmed `recover_task_binding` audit gates removal because the recovery
observation can be confirmed while settlement is still uncertain. Both commands
recheck the disposition under the run gate before removal and record the binding
recovery operation ID separately from terminal fields in the workspace intent.
The existing workspace checks, operator authorization and branch retention apply.

### Taskless ad hoc dirty results

When the managed checkout is otherwise valid and its observed engine has
drained, uncommitted changes at completion select one
`WORKSPACE_RESULT_UNCOMMITTED` Fail. The confirmed outcome is `failed` with
exit code 5. The branch and any observed committed head are partial evidence.
The checkout remains available for inspection. A failing disposition write can
leave the record `recovery-unsettled` after terminal confirmation. The original
host's exact dirty-result Fail receipt and independent drain proof still
permit eligibility checks for that record. Task-backed and pool recovery
continue through their own authority.

Look for `discardable: true` and the current record digest in
`weft workspace recovery-list --root SOURCE`, then use `recovery-discard`
with that workspace ID, digest and an operator reason. The list reports current
eligibility. The command checks it again, captures evidence and verifies it
before Git removes the tree. Discard returns the archive path and SHA-256 in
its receipt output. The owner-only ZIP under the selected runtime's
`workspace-recovery-evidence` directory survives worktree removal and can be
found again by repeating the exact confirmed request. It contains separate
binary staged and unstaged patches, nonignored untracked entries, and an
identity and member-digest manifest. The existing audit pins the archive hash.

If capture cannot finish or exceeds 64 MiB or 10,000 untracked entries, the
workspace remains inspectable at the path in the diagnostic. Inspect the
tree and fix the named barrier before retrying. For unsupported or oversized
material, preserve it independently before reducing the checkout to a
capturable state. If verification stops removal after the operation was
claimed, use the diagnostic's recovery-list command to inspect the retained
state and the uncertain audit.

The physical Fail descriptor uses a final byte-count footer, not delimiter regex
matching; the full grammar, bounds, file observations and operator procedure are
specified in [stage artifact hooks](stage-artifact-hooks.md#failed-execution-preserves-declared-files).

### Ad hoc interruption retention

The named ad hoc policy `retain-interrupted-recovery` keeps the per-lease
workspace after an unreported interruption. Its managed record carries
`recovery-unsettled` (`WorktreeRecoveryUnsettled`); this is recovery evidence,
not permission to resume or release a task guard. Owned engine processes must
stop and join independently of workspace retention. A lease loser cannot write
this disposition or clean the workspace; uncertain evidence remains held.

## Restricted independent stages

The [independent design stage](independent-design-stage.md) uses the existing
RunState writer, session-affinity anchor, RevisionBudget and RunFinalizer.
An optional artifact-stage planner supplies opaque exact-revision inputs or a
durable approved satisfaction receipt. Native independent visits record the
host-issued principal before launch and observed session before publication.
Revision routing traverses a declared edge with the same range checks and budget;
implementation resumes the author anchor rather than the preceding reviewer.

## Configured external reference observations

Both runners bracket each managed engine invocation, including retries and gate
rewinds, with `executor.ExecuteObserved`. The scope is `configured_git_refs_v1`:
read-only advertisements at pinned effective fetch/push destinations plus destination
configuration. Changes associated with the run's observable Git footprint select
one `EXTERNAL_EFFECT_VIOLATION` escalation
through `RunFinalizer` before dependent gates, artifacts or completion. An unreadable
baseline selects `EXTERNAL_EFFECT_CHECK_UNAVAILABLE` without entering the engine.
An uncertain started turn selects `EXTERNAL_EFFECT_RECOVERY_REQUIRED`, holds the
workspace and checkpoint, and submits no fallback report. Refused terminal delivery
retains its existing precedence. CLI diagnostics identify the retained branch/tree.

Attribution version 1 checks every changed ref before capping diagnostic examples.
A delta is associated if it names the exact managed branch, its new target is an
observed managed tip, its old target is an observed managed tip and the run could
have written the new value, or either target's complete object closure contains an object
new to the shared Git object store since initial engine admission and retained in
the attributable set. The run could have written the new value when the delta is a
deletion or the new object is held in the run's store: the initial inventory or the
attributable novel set. A push only transfers objects the pushing store holds, so a
run's rewind of a ref to a baseline commit, and its deletion of a ref that sat on
its tip, stay associated. The lease branch starts at the base commit, so the base is
always an observed tip; without the held condition, another writer advancing the base
branch on the same destination would count as the run's. That advance is judged by
the closure check instead. The rule still fails closed: an advance to an object the
run's store already holds, or one the run fetched during the attempt, stays associated.
For each observation, the set starts with shared-store novelty
and excludes a novel object only with positive foreign-worktree evidence and no own
reachability. Foreign evidence is the HEAD, HEAD reflog, checked-out branch and that
branch's reflog of another registered worktree in the same Git common directory.
Own evidence is the run worktree's HEAD and HEAD reflog plus the lease branch tip
and its observed reflog entries. Remote-tracking refs provide no worktree evidence.
The observer skips unavailable foreign worktrees and unreadable foreign tips.
If enumeration fails, the listing is invalid, or own reachability is uncertain, all
novel objects remain attributable. Failure of this optional proof alone does not
make an observation incomplete.

All ref namespaces, tag objects, merge parents, and both sides of deletes and rewinds
are eligible as remote deltas. The manifest preserves the initial inventory and
accumulated novelty and lease tips across invocations. Later observations recompute
the exclusion with current worktree evidence. Unreachable novel objects still count.
Complete disjoint changes are recorded as unattributed. The settled `unchanged`
status means complete evaluation found no associated changes even if the advertisements moved.

When complete advertisements confirm no ref deltas, attribution needs no local
branch or head graph: result validation retains its own outcome precedence. Footprint
capture still records objects when available; a failed capture is persisted as an
incomplete interval, so a later changed ref cannot be certified disjoint from that
interval. Unavailable advertisements, configuration or durable evidence still fail closed.

Before engine entry and when advertisements agree after the run, the observer
checks the shared object inventory without a full Git integrity walk. It
reconciles Git's object names with checked pack/index pairs and verified loose
objects across the repository and its alternates, including detached objects.
The packed check hashes compressed bytes and decodes the same index bytes it
checked. The observer verifies the managed base and live checkout trees and
their contents, plus the commits used as observed tips. In a single loose-only
store, it can use the authenticated object bodies from the same observation
instead of reopening them through Git. Git handles packed, alternate and
uncaptured object bodies. Committed ref enumeration rejects unreadable or
missing targets. It skips transient ref locks and does not walk sibling
worktree administration. The final fence checks file metadata for in-place
changes and can reuse directory listings whose metadata is stable. When the
only published changes are new loose objects or loose files with the same
inode, mode and size and a newer mtime, the census can rehash those files
once, reread the Git object and committed ref inventories, and fence the
extended view. Git can refresh the mtime when it writes an identical loose
object. The full censuses still have at most one fresh re-attempt under the
original phase budget. Movement that prevents a complete fenced view leaves
the observation unavailable.

Ref changes still require strict verification of the current shared store and
the graph evidence used for attribution. The manifest retains pack/index
identities whose object mappings have yet to be strictly verified. If a required
original pair has disappeared, evidence depending on that census stays unknown.
Exact managed-branch and observed-tip matches can still associate a change.
An earlier strict manifest remains usable.

The strict path still uses `git fsck`. It conditionally adds `--no-references`
on supported Git versions for transient branch locks. Git can still read sibling
worktree administrative files while Weft is creating or removing them.
After an unlocked failure, the observer repeats the same strict read once under
the source common-directory lock shared by Weft's allocator and remover. A clean
strict read is the verdict, and waiting for the lock consumes the existing
observation budget. Local destination inspection remains read-only.

Graph inspection reads the managed repository or a pinned local-file destination
without importing objects. A hosted ref whose complete graph is missing locally is
unknown and requires `EXTERNAL_EFFECT_RECOVERY_REQUIRED`, even when another actor
probably moved it. **It is never passed through as an unrelated change.** When
`rev-list` fails on a delta target and the strict path positively proves the
object absent (`git --no-replace-objects cat-file -e <oid>` exits 1, strict
`git fsck` passes, and repository identity is unchanged), the closure error wraps
`EffectCommitTargetAbsentError`; if all unknown deltas are explained only by that
absence and no census or manifest incompleteness applies, the `attribution_unavailable`
recovery carries `error_class=commit_target_absent`. Retired-pack census
uncertainty and store corruption never produce `commit_target_absent`. Operators
of busy shared hosted repositories should expect recovery in this case. There is no
automatic object download, rebaseline, or retry fallback.

The host's advertisement read (`ls-remote --refs`, never a fetch) uses the
operator's own system and global Git configuration and credential helpers, including
the selectors that locate that configuration. It runs outside any repository, so
repository-local configuration does not apply, and terminal prompts stay disabled:
a destination the operator's configuration cannot read still selects
`EXTERNAL_EFFECT_CHECK_UNAVAILABLE`. `credential.*` and `http.*` settings are part
of the pinned destination configuration; changing them is a configuration change.
After a successful authenticated read, Git asks the operator's credential helpers
to approve (store) the credential, as any `ls-remote` does. This grants the engine
nothing: its credential restrictions for push remain unchanged.

A sibling publishing an object the run also reaches still triggers a violation
(fail closed). Objects that enter the shared store without foreign worktree
evidence also remain attributable (fail closed): for example, a concurrent `git
fetch` that brings in another actor's change to an observed destination. An engine can evade association by deliberately planting its commit
only in a sibling worktree's HEAD or reflog (fail open). This is the same class of
deliberate evasion as the erased-orphan case in KB 87752f1b. Objects recreated identically from the initial
inventory without an observed branch visit cannot establish authorship from snapshots.

Process ancestry and the process census are never attribution evidence. The census
proves scoped drain. Its residual roster records remaining process identities and
the leader anchor. It supplies neither lifetime genealogy nor evidence of which
process wrote a ref. See [observed launches and the process census](execproc-cli-primitive.md#observed-launches-and-the-process-census).

KB 87752f1b also records two limits of this snapshot observer. In the erased-orphan
evasion, an engine publishes an orphan commit and erases every local trace before
the post-check, making it indistinguishable from a foreign push. Under the
transient-restore exclusion, a change published and restored within one turn is
outside scope. Prevention of engine pushes belongs to the sandbox/credential layer,
not to this observer.

### Attested attribution (version 2)

A host that can prove exclusive ref-write authority over an invocation may bind
the `ExternalEffectAuthority` port before the engine can write. The observer then
uses attribution version 2 for that workspace and never downgrades it. The host
commits the run's possible write routes (effective destination identity, the
invocation-bound channel and its enforced destination-ref scope) and returns an
opening cursor. The observer persists the binding and cursor in the immutable
baseline manifest with the pending record. After the engine returns, the host
fences new writes and seals coverage: each accepted ref-changing transaction
carries the canonical destination, full ref, before/after OIDs (empty for a
creation or deletion) and a stable sequence. An ambiguous acknowledgement leaves
an unresolved intent.

The decision follows accepted transactions, not object novelty or ref names:

- Any accepted in-scope transaction by the run's channel is
  `EXTERNAL_EFFECT_VIOLATION`, using the accepted transition even when
  advertisements show no net delta, the run's local ref was rewritten or erased,
  or another writer restored the previous value.
- A complete seal with no accepted run transaction and complete advertisements,
  configuration and durable evidence is `unchanged`. Each observed delta is
  recorded as unattributed foreign and needs no remote target inspection or
  object download.
- A missing, stale, incomplete, inconsistent or unresolved authority proof is
  `EXTERNAL_EFFECT_RECOVERY_REQUIRED` with `attribution_unavailable`. A missing
  seal is always material even when advertisements agree.

The v2 scope covers every ref the bound principal can update, including
branches, tags and hidden refs, and is not limited to read advertisements.
Lease-tip reachability, shared-store object novelty, reflogs and advertisement
names cannot identify a writer and are not used. The boundary is the only
source of attribution; the observer retains interpretation, durable evidence and
the recovery paths. The host credentialed read-only `ls-remote` rules are
unchanged, and no fetch resolves attribution.

Attribution version 1 remains the default for a workspace whose first invocation
had no bound authority, for unsupported callers and for legacy workspaces. It
retains the snapshot-footprint rule, foreign-worktree exclusion and its
erased-orphan and transient-restore limits. A v2 workspace resumed without its
authority port recovers rather than downgrading. The narrowed rule is used only
on a launch boundary proven to cover all engine write routes into the configured
destinations; until such a boundary exists, snapshot observers keep the prior
footprint rule.

This is detection, not prevention or writer attribution. Unconfigured destinations,
hidden refs and metadata-only external APIs are outside the scope.
A successful unchanged observation is not a universal absence
certificate. Explicit legacy observational callers retain their limited contract.

### Cooperative engine launch safeguards

The built-in CLI adapters remove explicit denylists of inherited Git/forge push
credentials, SSH-agent variables, command-config overrides and repository selectors.
KB 5ea51049 (operator decision, 2026-10-27) approves the separate tested
`repositorySelectorVariables` list within KB 1f11efe5's cooperative-safeguard scope:
`GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`,
`GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_NAMESPACE`,
`GIT_CEILING_DIRECTORIES`, `GIT_DISCOVERY_ACROSS_FILESYSTEM` and
`GIT_IMPLICIT_WORK_TREE`. Callers, including Git hooks inheriting `GIT_DIR`, must
pass the intended workspace explicitly; carrying a selector does not itself refuse
launch. Model-provider credentials, provider URLs, proxies, engine home/config and
unrelated runtime settings remain preserved. The inherited `WEFT_TASK_TOKEN` is
replaced only by the invocation's explicitly bound token, for every engine.

Git is required to verify push protection (KB 5ea51049); see the
[minimum and invocation inventory](git-requirements.md). The launcher resolves Git
once and runs it directly in the engine's effective Git cwd under the filtered
baseline environment. `GitWorkspace` must be that absolute effective cwd after
native workspace flags; empty uses the frozen process cwd. Supported PATH entries
must be canonical absolute paths. Before using the resolved Git, bounded inspection
of every entry through its supplier, including skipped entries and each candidate's
symlink hops, rejects process-relative namespaces such as procfs self/pid selectors
and Unix descriptor paths, including indirect aliases. PATH is never rewritten.
Lookup, startup, unsupported binding or discovery failure refuses with typed
`LaunchGitUnavailableError` and fixed installation/repair/PATH/workspace guidance.
Hosts without runnable Git cannot launch engines, even from non-repositories. The
typed error, its safe cause chain and preparation stderr contain no Git paths, URLs
or raw Git/OS errors. Host-generated event reasons,
evidence `Source` and engine-identifying log attributes carry a non-path
adapter/engine identity, never the configured absolute executable path. Shared
adapter diagnostics replace embedded executable paths in host-rendered OS errors
without changing error classification or launch behavior. Arbitrary child-produced
stdout, stderr and protocol content remain preserved evidence and are outside this
policy; it is not an output-content redaction guarantee.

Baseline-only launch is admitted solely on the actually-run **trusted host Git**'s
complete exact recognized not-a-repository diagnostic, exit 128 and empty stdout.
This is not executable authentication: a deliberately substituted shim printing
that diagnostic remains cooperative residue under KB 1f11efe5. A genuine nonrepo
with usable Git still starts. Localized or warning-prefixed negative output,
permission/ownership/config errors, unexpected output and interrupted/truncated
observations refuse. No locale or trust override is applied. Every named Git
verification step is bounded by the shared verification ceiling, which starts
before workspace preparation: a step uses the earliest of the remaining
ceiling, an earlier positive invocation timeout and the parent deadline, and
has no allowance of its own. A spent ceiling refuses before the next Git child
or version check starts, and a step that outlasts it refuses with a timeout
naming that step. A separate per-step cut-off was removed because it only
refused transient stalls the ceiling would have absorbed: one `git remote` exec
stalled past 2s on a loaded shared host, while measured on that host under
package-test load the whole verification stayed an order of magnitude inside
the ceiling (the calibration is recorded beside `launchGitBudget`). Preparing
the ad hoc scratch directory and its scoped configuration runs no Git child and
cannot be interrupted; a filesystem stall there once refused a launch mid-run.
It counts against the ceiling like every step. The parent's deadline counts as spent
only when the parent context itself reports expiry. A runner's armed attempt
timer advertises a wall deadline but enforces it through its `TimeoutSource`,
which may fire later. A live parent past its advertised deadline therefore
launches, and the run reports the parent's own expiry as the typed execution
timeout. The step context bounds the entire
version check, including cache waiting. In-flight version probes share only when
the executable identity and effective subprocess bound match. Completed stable
verdicts are reusable across bounds.

Expiry returns a typed `LaunchGitTimeoutError` carrying the budget kind and
duration, the verification step and a safe Git command label. It wraps
`context.DeadlineExceeded` and the launch-refusal sentinel. Its message confirms
that push protection remains enabled. Missing Git retains
`LaunchGitUnavailableError` and its installation guidance. Both diagnoses refuse
launch without weakening push protection or exposing raw process errors.

Every discovered repository proves invocation-local counted-config delivery with a
fresh nonce, including repositories with zero remotes; the probe pair is discarded.
Credential helpers and prompts are disabled. Reset-then-deny (B) is tried first:
each discovered remote receives an empty push URL reset followed by the denied
destination. Its entire effective push URL list must verify as exactly the single
denied URL. Only a successful command with a semantic mismatch permits a fresh
deny-only candidate (A); every remote is rechecked from the beginning under A.
Command errors, truncated output, invalid names and any unverified destination
refuse launch. Blanks, duplicate denied entries and lists merely containing the
denied URL are not accepted. A failing final push status cannot prove no destination
changed. Local commits and credential-free fetch keep their normal paths.

Upstream Git 2.46.0 introduced empty-value reset for remote URL/push URL lists.
Older Git can retain explicit push URLs despite B's reset. A can safely work when
there is no surviving explicit push URL: its explicit entry overrides fetch URLs
and `pushInsteadOf` for that remote. If another push URL survives in any effective
scope/include, A also refuses. B remains preferred because its retained reset still
clears push URLs added later to already discovered remotes; A cannot offer that
protection against later configuration changes.

Counted command-config delivery appeared upstream in Git 2.31.0, below the
supported minimum. Failed delivery still refuses launch with the observed
verification error; it does not produce a version-based compatibility diagnosis.
Failed B and A verification on a supported pre-2.46-labelled build may return
`LaunchGitCompatibilityError` with normalized numeric version, upstream reset
feature boundary and fixed observed-failure reason. This is conditional guidance:
vendor builds can backport support and URL rewrites can cause refusal independently.
Inspect effective push URL scopes/includes and rewrites and use a build with the
needed support. Upgrading alone may not resolve refusal; verification must still
pass. Above the supported minimum, passing backports need no 2.46 version gate.
Unknown/new versions and failed diagnosis remain refusals. Version diagnosis
is bounded by the remaining verification ceiling. A diagnosis
that times out preserves the push URL mismatch refusal already established.

These are cooperative safeguards, not containment (KB 1f11efe5). A determined
engine can replace environment/configuration, use direct or delegated clients,
recover readable credentials, or write permitted Git metadata and still push.
Longer **or equal-length** inherited `pushInsteadOf` matches can defeat the
explicit-URL catch-all. Downstream tool-environment filtering can discard injected
settings. Runtime rebinding, changed filesystem/config views and new repositories
or remotes remain residue. Source remotes are snapshotted each invocation, not
continuously frozen; scratch repositories created inside a run are excluded from
this delivery contract. Source-repository remotes and network destinations count.

Bound ad hoc CLI launches allow fixture pushes whose absolute path or local
file URL starts with the fresh private engine temp directory. The launch pins
configured remote names in the source repository's Git directory and its linked
worktrees. KB 56cea5fd accepts two limits. Git can resolve symlinks and parent
segments outside the allowed prefix. Other repositories in the engine process
can use their own explicit push URLs even when a remote name matches a pinned name.

The operator's footprint-based ref-observer decision retains the known evasion in
which an unrelated orphan is pushed and every local trace is erased before the
postcheck. Within-turn push/restore and metadata-only effects also remain outside
its proof. The launch safeguards do not widen that observer's reach: unchanged
observations are not proof of no external effect. Protected engine, provider and
launcher configurations and the managed Git writable-root grant remain unchanged.

## Scheduler reporting identity

Both scheduler placements keep their existing single `RunFinalizer`. A terminal
command freezes its effect ID and acquisition before reporting, and uses the
provider's composite lifecycle command. Completion includes claim/session closure;
escalation includes the existing pause/outbox intent. A fencing refusal is typed
lease loss and permits no task-ID fallback report. Acknowledged receipts alone
permit queue Ack. Unknown delivery stays unknown and is reconciled through the
same persisted provider head, receipt and outbox.

Scheduler session attachment must be acknowledged before an acquisition-bearing
engine starts. Informational completion events do not create another terminal
write. Local tracker cleanup compares the exact acquisition and session, and
provider cleanup retains the capture through detached cancellation.

A process-capacity override retains its unknown material obligation. Dedicated
workspace admission repeats the provider's retained-root predicate inside Ack
before the real persistent provisioner returns a workspace. This is neither a
second terminal report nor a replacement finalizer. The explicit remedy is an
operator-selected existing isolated policy and worker restart; capacity release
never silently changes workspace strategy.

There remains one active checkpoint projection per task. For an authenticated
isolated successor, replacing an operator-released predecessor's projection is
allowed only with the original complete checkpoint retained on its hold (or
recorded absent). Its first save starts a separate invocation ledger; subsequent
saves merge only that successor's ledger. Bound cleanup addresses only its own
projection. Unknown originals remain retained and excluded from automatic resume.


## Execution timeout and unproven process drain

Every shipped engine adapter is process-backed and enters the shared execproc
launch/termination controller. Execution timeout cancels the attempt, sends group
SIGTERM, waits a bounded grace and escalates to SIGKILL if necessary. The event
collector is joined through its bounded stop barriers. A signal or a joined leader
alone never proves the descendant census empty.

A proven-drained timeout keeps its typed `EXECUTION_TIMEOUT` outcome. Taskless
and task-backed ad hoc runs can save uncommitted edits from the built-in local
managed Git workspace. Before terminal delivery and workspace disposition, the
finalizer requires positive drain evidence for every observed scope, including
at least one launched and joined scope. The managed provisioner checks active
authority, takes the repository lock followed by the record lock and publishes
a commit with a compare-and-swap on the lease branch. The previous tip is the
parent. The commit carries `Weft-Result-Kind: uncommitted_snapshot/v1`. The
snapshot step leaves the settled external-effect record intact.

The snapshot contains eligible tracked edits and deletions and nonignored new
files. It takes working-tree bytes when the index differs, including binary
bytes and symlink targets. The real index and worktree remain available for
inspection. Runtime and engine scratch paths are excluded. Unsupported or
oversized content keeps the workspace with a typed status. The capture budget
is five seconds, bounded by caller and lease authority, with a 64 MiB and
10,000-path ceiling. A capture deadline is explicit in dispatch output.
Recover uncaptured bytes from the retained workspace before requesting its
removal. Git durability is local to the original repository.

The snapshot remains non-success evidence. Dispatch and run inspection name its
ref and full commit, and managed gates, completion and certified continuation
refuse a marked commit in the candidate history. Recover the changes into an
ordinary run to obtain new gate evidence. A clean, proven-drained timeout can
qualify for the unmoved lease branch exception in either placement. An unknown
drain retains the typed process observation cause, checkpoint and workspace
without taking a snapshot.
Diagnostic wrappers render fixed safe text while preserving errors.Is/errors.As
on the original cause. External-effect Escalate remains the single terminal
winner when it coincides with timeout; AttemptTimeoutFact is safe diagnostic
context, not a second outcome or report. The same sole RunFinalizer freezes the
drain annotation on Fail, lease loss or Escalate, and accepted delivery alone
cannot authorize cleanup of unproven material. Terminal precedence, one report
per lease and the lease-wide revision budget are unchanged.

Declared providers hold capacity when proof is unknown; an explicit audited
capacity waiver does not alter that process/material fact. Holds otherwise remain
indefinite pending an authorized recovery contract. Undeclared providers retain
legacy capacity retirement with an explicit WARN and latest-local listing marker;
the host does not pretend they implement the holding guarantee.

### Troubleshoot dispatch

The foreground outcome line and `--output-format json` report the reason,
cause and next step. Provider errors retain their public code, message and
received details. The recovery fields identify the exact retained binding or
workspace when the host can verify that material. An unavailable or incomplete
scan indicates that inspection could not establish the retained state.

For a pool admission policy refusal, the CLI prints a refusal line and the
MCP error result includes `error_kind`, `reason_code`, `cause` and
`next_step`. A guarded submission also carries its recorded submission
outcome. The host supplies guidance from the validated reason.

For a retained commit with `ENVIRONMENT_PROBLEM`, see
[environment reports after a commit](#environment-reports-after-a-commit).

<!-- weft:generated id=adhoc-troubleshooting -->
| Reason code | Cause | Next step |
| --- | --- | --- |
| `CLAIM_HANDOFF_INVALID` | Invalid claim handoff. | Supply both --design-cleared-by and --design-cleared-reason with nonblank values for a stored task and --placement adhoc. |
| `CLAIM_HANDOFF_UNSUPPORTED` | The daemon cannot acknowledge a claim handoff. | Upgrade the active provider to support daemon:adhoc-claim-v1 and restart. |
| `DISPATCH_FLAG_UNSUPPORTED` | The flag is not supported by the selected placement. | Use --placement adhoc or remove the flag. |
| `ENGINE_AUTH_UNAVAILABLE` | The selected engine's readiness probe proved no usable model-provider credential, before any run effect. | Log in to the engine's model provider, or supply its API key, in the environment you dispatch from; then redispatch. |
| `ENGINE_UNAUTHENTICATED` | The engine could not authenticate with its model provider: no credential is configured, or the provider rejected it. | Log in to the engine's model provider, or supply its API key, in the environment you dispatch from; then redispatch. The engine_failure line quotes the engine's own message. |
| `ENVIRONMENT_PROBLEM` | The engine reported an environment problem that prevented progress. | Inspect the run for the kind and redacted detail. Repair the environment before retrying or leave the task blocked. |
| `EXECUTION_CONTRACT_UNSUPPORTED` | The execution contract or its version is unsupported. | Check the host and provider execution contract versions. |
| `EXECUTION_FEATURE_UNSUPPORTED` | The selected placement or provider does not support a requested execution feature. | Use a placement and provider that supports the reported feature. |
| `EXECUTION_TIMEOUT` | An engine attempt ran past its effective execution_timeout. A clean, undelivered, unmoved branch can be removed after proven drain. | Inspect any retained result or recovery material, or the reported error after removal. Adjust the stage's execution_timeout (workflow stage execution, or the executor's execution_timeout in daemon.yaml) before redispatch. |
| `EXECUTOR_REQUIRED` | The run needs a selected executor. | Supply --executor with one of the available executors. |
| `FIX_BASE_CHANGED` | The retained branch or source changed. | Verify both tips before retrying. |
| `FIX_BASE_MERGED` | The source already contains the result. | Use ordinary work on the integrated source. |
| `FIX_BASE_MISSING` | The retained branch is missing. | Inspect the original local delivery. |
| `FIX_BASE_NOT_TASK_RESULT` | No matching completed delivery for this task. | Check the task and retained local result ref. |
| `FIX_BASE_UNVERIFIABLE` | The completion or local history cannot be verified. | Inspect the original run and source checkout. |
| `FIX_FEEDBACK_INVALID` | Review text is unavailable or invalid. | Supply a nonblank UTF-8 regular file up to 64 KiB. |
| `FIX_INPUT_INVALID` | Invalid fix request. | Supply one stored ad hoc task, --fix-base and --fix-feedback-file together. |
| `FIX_POSITION_CHANGED` | The provider position or stage input changed. | Inspect the task and current approval before retrying. |
| `FIX_PROVIDER_UNSUPPORTED` | The active provider cannot perform an audited fix. | The active provider lacks fix-round support. Start a fresh dispatch without fix flags, or apply the reviewer feedback in a manual lane. |
| `FIX_RESUME_UNSUPPORTED` | A fix starts a fresh session. | Remove session and continuation options. |
| `GATE_RUN_BUDGET_EXHAUSTED` | The run budget ran out for starting the gate. | Increase --timeout to cover work before each gate and its full request limit. |
| `PROGRESS_REPORT_REFUSED` | The provider acknowledged and rejected the write. | Correct the reported precondition before redispatch. |
| `PROGRESS_REPORT_UNAVAILABLE` | The host could not confirm the write. | Inspect the run and recovery state before redispatch. |
| `PROMPT_EMPTY` | The supplied prompt was empty. | Supply non-empty prompt text, then retry. |
| `PROMPT_FILE_UNREADABLE` | The prompt file could not be read. | Correct the path or permissions, then retry. |
| `PROMPT_SOURCE_CONFLICT` | More than one prompt source was supplied. | Supply exactly one of --prompt, --prompt-file PATH, or --prompt-file - and retry. |
| `PROMPT_TOO_LARGE` | The supplied prompt exceeded the supported size. | Shorten the prompt or split the work, then retry. |
| `RANGE_AMBIGUOUS` | More than one forward path connects the requested states. | Select endpoints with a unique forward path. In the stock workflow, needs_design..claimed is ambiguous because both the direct needs_design -> claimed edge and needs_design -> design_ready -> ready_for_implementation -> claimed connect them. Pass needs_design..ready_for_implementation for the ordinary design approval path (then claim from ready_for_implementation), or needs_design..implement_design for the author route through design_ready, design_resume and design_claimed. |
| `RANGE_ENDPOINT_UNKNOWN` | An endpoint is not a state in the active workflow. | Choose a state from the reported valid states. |
| `RANGE_INVERTED` | The requested end precedes the entry in the workflow. | Choose an end reachable after the entry. |
| `RANGE_NOT_CONTIGUOUS` | The endpoints do not delimit one contiguous forward path. | Choose endpoints on a single forward path. |
| `RANGE_PLACEMENT_UNSUPPORTED` | Bounded foreground execution requires ad hoc placement. | Use --placement adhoc with --stage-range. |
| `RANGE_POSITION_UNAVAILABLE` | The provider could not establish the task's range position. | Ask the provider owner to check the task's current position before retrying. |
| `RANGE_REVISION_OUTSIDE` | A revision would leave the admitted range. | Inspect the run and choose a range that includes the revision target. |
| `RANGE_SAME_ENDPOINT` | The entry and end name the same state. | Choose distinct endpoints in forward order. |
| `RANGE_START_MISMATCH` | The requested entry differs from the task's recorded position. | Use the recorded position as the entry or correct the task's position through its provider. |
| `RANGE_SYNTAX_INVALID` | The range syntax is invalid. | Supply --stage-range ENTRY..END once with two exact state names. |
| `RANGE_TASK_REQUIRED` | A workflow range requires a stored task. | Pass the task ID with --stage-range. |
| `RANGE_WORKFLOW_REQUIRED` | A workflow range requires a resolved staged workflow. | Select a staged workflow for the task. |
| `RUN_TIMEOUT` | The ad hoc run exhausted its wall-clock budget across stages, attempts and gates. | Inspect retained work with weft workspace recovery-list before redispatching with a longer --timeout. |
| `STAGE_ENGINE_UNAVAILABLE` | The selected executor cannot run here. | Repair the named executor or select an available one. |
| `STAGE_MODEL_REQUIRED` | The selected stage needs a model to open its session. | Supply --model or configure the model for this executor or stage. |
| `TIMEOUT_INVALID` | The per-run --timeout was not a positive duration. | Pass a positive Go duration such as 45m, then retry. |
| `adhoc_dispatch_invalid_input` | The command arguments failed validation. | Correct the reported flag or argument with `weft tasks dispatch --help`. |
| `adhoc_dispatch_prepare_failed` | The host could not finish the reported preparation step. | Correct the reported source, task or executor problem before dispatch. |
| `adhoc_dispatch_provider_refused` | The provider rejected or could not confirm the reported operation. | Give the provider owner the error kind, public message and operation. |
| `adhoc_dispatch_run_failed` | The foreground run did not complete successfully. | Inspect the reported run error and any recovery evidence before redispatch. |
| `adhoc_dispatch_timeout_below_gate_limit` | The explicit ad hoc run timeout is shorter than a gate the run will evaluate requires. | The named minimum covers one gate request. Allow additional time in --timeout for all preceding work, including revisions, or omit --timeout to use the derived default. |
| `adhoc_effect_root_mismatch` | The store's effect root differs from its pinned locator. | Run with `WEFT_RUNTIME_DIR` set to the pinned root. |
| `adhoc_issuer_authority_absent` | The selected authority root has no enrolled issuer authority for this source. | Set `WEFT_ADHOC_AUTHORITY_ROOT` to an independent private persistent authority directory outside the source and runtime, then enroll or re-export. |
| `adhoc_issuer_authority_unsafe` | The selected authority path is not a private owner-only directory or a regular file. | Repair ownership and permissions (directories 0700, files 0600), or point `WEFT_ADHOC_AUTHORITY_ROOT` at a private authority root. |
| `adhoc_reference_bootstrap_required` | The host issuer or provider attachment is missing or unusable. | Use private authority storage; enroll or repair the attachment. |
| `adhoc_reference_cancelled` | The provider recorded cancellation of that reference. | List recovery records and follow the exact acquisition's settlement state. |
| `adhoc_reference_cross_lease` | The reference belongs to a different acquisition. | Inspect the original run and recover its binding if retained. |
| `adhoc_reference_expired` | The reference's valid admission window has ended or clock skew exceeds it. | Check host/provider clocks and settle outstanding work before fresh dispatch. |
| `adhoc_reference_invalid` | The reference or command failed protocol validation. | Give the provider owner the operation and kind. |
| `adhoc_reference_issuer_untrusted` | The provider could not authenticate the issuer or attachment. | Verify the original issuer and its configured provider trust. |
| `adhoc_reference_journal_rollback` | The selected issuer cannot prove continuity with the source journal. | For a proven locator mismatch, set `WEFT_ADHOC_AUTHORITY_ROOT` to the validated recorded root. Otherwise run `weft workspace recovery-list --root <root>` in the original runtime. |
| `adhoc_reference_legacy_recovery_required` | Legacy effects still need the original host and provider. | Drain with the previous host and provider before upgrade. |
| `adhoc_reference_provider_unavailable` | The selected provider could not complete this step. | At scope lookup, have the owner check that this task has a published ad hoc scope. After issuance, inspect recovery before retrying. |
| `adhoc_reference_receipt_missing` | The provider cannot find the original receipt. | Use audited recovery to inspect or obtain a cancellation tombstone. |
| `adhoc_reference_recovery_required` | The issuer has unsettled work that prevents the requested operation. | List retained bindings and settle the named acquisition. |
| `adhoc_reference_required` | The endpoint expects a supported signed ad hoc contract. | Check host/provider compatibility. |
| `adhoc_reference_reused` | A reference or operation ID was presented with different facts. | Have the provider inspect the exact original operation. |
| `adhoc_reference_scope_mismatch` | The reference and selected source, store or task scope disagree. | Verify the selected source and provider store; have the owner check the task scope. |
| `adhoc_reference_stale` | The reference is no longer eligible for first use. | Inspect the original acquisition and settle it before redispatch. |
| `adhoc_task_binding_retained` | The task still has an unresolved ad hoc binding left by an earlier run. | Run the reported recover-binding command and follow its instructions for checking the claim. |
| `claim_already_held` | This actor already holds the claim. | Omit the handoff flags when continuing the same claim. |
| `claim_authorship_mismatch` | The claimant differs from the approved design author. | Use the original author or retry an authorised handoff with a fresh admission key. Supply both --design-cleared-by and --design-cleared-reason with nonblank values for a stored task and --placement adhoc. |
| `claimed_by_other` | The task is already claimed by another actor, so ad hoc preparation could not reserve it. | Run `weft tasks get --task-id <task-id>` to check the current claim. Release a stale claim with `weft tasks release --task-id <task-id> --agent-id <claimant>` (or have that claimant release it), then dispatch again. |
| `dispatch_admission_policy_refused` | Provider admission policy refused the pool submission. | Follow the guidance for the reported reason code. |
| `dispatch_project_workflow_invalid` | The project's active workflow file exists but cannot be loaded. | Fix the file at the reported path and line, then dispatch again. |
| `dispatch_workflow_required` | The stored task has no resolved workflow. | Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again. |
| `implementation_dependencies_blocked` | The provider refused the ad hoc reservation because the task has unfinished direct dependencies. | Complete the blocking tasks, or remove an obsolete dependency with `weft tasks remove_dep --task-id <task-id> --depends-on-task-id <blocker-task-id>`, then dispatch again. |
| `status_not_claimable` | The task status is not claimable, so ad hoc preparation could not reserve it. | Run `weft tasks get --task-id <task-id>` to check the current status, then move the task to a claimable status with `weft tasks update --task-id <task-id> --status <claimable-status> --agent-id <agent-id>` before dispatching again. |
| `task_hold_conflict` | The task is already claimed. | Pool runs claim at entry. Dispatch an unclaimed task and do not pre-claim it. |
| `task_missing` | The task does not exist in the selected provider. | Verify the task ID and selected provider before dispatching again. |
| `task_state_unavailable` | The task state is unavailable or ineligible for a fresh pool run. | Check the task's current state in its provider before dispatching again. |
<!-- /weft:generated id=adhoc-troubleshooting -->

### Retained ad hoc task bindings

A refused or failed ad hoc run may retain a task binding. If the provider
reserved a guard, the claim may stay held until recovery settles the binding.
Follow the procedure for the binding named in the outcome.

1. **Use the run's original source, runtime and authority root.** List retained
   bindings independently of their worktrees with
   `weft workspace recovery-list --root <absolute-source>`. `binding_scan` reports
   whether the host read its authoritative inventory. When it is `unavailable`,
   `binding_scan_step` names the step that failed (`journal_scope`,
   `authority_config`, `issuer_open` or `inventory_read`) and
   `binding_scan_detail` gives a fixed sentence for it. For `issuer_open` the
   detail names the issuer directory tried. Stores opened by a current host also
   record their authority root: when it differs from the root tried and passes
   validation (a clean absolute path to an owner-only directory owned by you),
   the detail names it as recorded by the store. Rerun with
   `WEFT_ADHOC_AUTHORITY_ROOT` set to it. The recorded root is advice only;
   recovery never opens it. A store without the record says so and names the
   issuer digest to look for.
2. **List.** Each retained row supplies the binding ID, run and issuer epoch,
   grant and binding states, unresolved operation IDs, record digest and command
   arguments.
3. **Settle** with an operator reason:

   ```text
   weft adhoc recover-binding <binding-id> --root <absolute-source> --expected-record <digest> --reason '<reason>' --json
   ```

4. **Verify** that the row is absent from a fresh list, and record the receipt
   digest.
5. **Check the claim** in the original checkout with the printed
   `weft tasks get` command. If a claim remains, run the printed
   `weft tasks release` command with your own agent ID. Follow the
   provider’s instructions. Stop if ownership changes.

For weft-local, recovery leaves the claim intact. When the release refusal
can match the claimant to a closed release receipt and retired session
with no competing hold or active session, it prints the next commands.

- For `claimed` or `in_progress` with no outstanding design, the coordinator
  can release the claim using the quoted coordinator identity.
- For `design_ready` or a claim awaiting design approval, update the task to
  `needs_design` with your own ID. Releasing to `todo` would leave the
  design requirement unmet and block workflow entry.
- For `needs_design`, dispatch directly.

After any required repair succeeds, run the ad hoc dispatch printed by
`recover-binding` in the original checkout. The host uses the submitted run's
executor, model and workflow selector. Stage settings still come from the
workflow. If the host cannot establish the selections or the old run used
a stage range, it asks you to supply the original selections manually.
The new reservation takes the claim. An existing draft still belongs to
its author and may stop the new run at artifact preparation.

`recover-binding` takes these flags:

<!-- weft:generated id=recover-binding-flags -->
| Flag | Required | Meaning |
|---|---|---|
| `--root <value>` | yes | absolute original source checkout |
| `--expected-record <value>` | yes | binding record digest from workspace recovery-list |
| `--reason <value>` | yes | operator reason recorded in the audit |
| `--accept-unproven-drain` | no | accept residual identity uncertainty for this guard only (requires --expected-revision) |
| `--expected-revision <value>` | no | binding revision from workspace recovery-list for --accept-unproven-drain |
| `--allow-unknown <value>` | no | audited justification for an authenticated cancel when receipt lookup is unavailable |
| `--legacy-host-attestation <value>` | no | audited statement that this machine and PID namespace ran a binding recorded without dispatcher identity |
| `--json` | no | emit the settlement receipt as a single JSON object |
<!-- /weft:generated id=recover-binding-flags -->

By default the command requires proof that the run's owner is gone and that its engine
processes drained. A live owner, an unverifiable owner or an unproven drain
leaves the binding held.

- **Owner proof.** A current binding records its native dispatcher identity;
  the command requires that dispatcher's absence from a complete native census
  on the same host and boot.
- **Legacy bindings.** A binding created before dispatcher identity was recorded
  carries no host or PID-namespace identity, so no observation can tie its PIDs
  to this machine. It is refused until you add
  `--legacy-host-attestation '<statement>'`, stating that this is the machine,
  and the same PID namespace (not a container), that ran the binding. The
  statement and your UID are part of the audit, so a retry must repeat it
  exactly. The recorded owners are each execution drain's runner and its
  receipt's leader and roster; a drain without a receipt, or a binding with no
  drain at all, stays refused. Only a binding with no dispatcher identity record
  at all is treated as legacy; an unreadable or unconfirmed record stays
  refused. Each refusal names the PID it could not account for.
  - Without a reboot since those processes started, none of them may be
    present and no live process may share a recorded process group. A process
    started since the run whose owner cannot be read refuses, and one of your
    UID must not run from the source checkout or a managed workspace. One
    whose executable has no absolute path cannot be placed, so it also keeps
    the binding held, under its own reason that quotes the recorded path:
    Darwin records the path as it was spelled at exec, so a program started
    by a relative path (`./tool`) has no location to judge. That refusal
    reports a process that could not be placed, not one found in the checkout
    or a workspace. One
    that cannot be read is
    read once more: gone or exited is accepted, and a readable image is
    checked by location. A process that read finds exiting is not taken for
    either: recovery waits within the original inspection deadline for the
    kernel to report it exited or gone, and one still exiting at the deadline
    keeps the binding held. A recorded PID or process group refuses on
    presence and never reaches that wait.
  - A process that forked and never executed still runs the image it
    inherited, and no later exec is coming to wait for. When its visible
    ancestry reaches no recorded owner or group, recovery reads the kernel's
    own path for that image (`proc_pidpath` on Darwin, `/proc/<pid>/exe` on
    Linux), never its arguments, and checks it by location like any other
    process. The read sits between two reads of the same process that must
    both show the census's birth, parent, group and credentials and no exec.
    A failed read, a set-id process, and an empty, relative or deleted image
    give no image, and the row falls back to the older evidence: on Darwin
    its readable same-user parent's executable, or, when the parent is
    present but cannot supply that, a wait for exec within the original
    inspection deadline followed by a fresh read with matching birth,
    topology and credentials; on Linux the binding stays held. An observed
    fork of a recorded run remains an obstruction, and an unresolved row
    keeps the binding held.
  - Known limit (KB 49a7779f, operator decision): an image cannot tell the
    run's own fork from a stranger's, because a fork runs its forker's image.
    A never-executed descendant of the run that was orphaned and sits in a
    process group the run did not record is admitted when its image lies
    outside the checkout and the workspaces. An executed descendant in the
    same position was already admitted (KB a5e7a9c2); this makes the two
    cases behave alike rather than refusing one only because it never
    executed.
  - A reboot after every recorded start proves those processes dead. Because
    the boot time moves when the clock is stepped, a live process of yours that
    holds a recorded PID or process group still refuses after an apparent
    reboot, as does one running from the source checkout or a managed
    workspace.
- **Drain proof.** An engine drain must be proven drained or never started. A
  drain left unknown is accepted only when its receipt records a sampler fence
  and no issue but sampling outages (the fence, stale sampler results and
  unavailable snapshots), and the same complete census proves its retained
  processes gone. Any other recorded issue keeps it refused. Such a receipt's
  drain may also have been left unknown by a failed stop of the process tree,
  which records no issue; the complete census still has to show the retained
  processes and their descendants gone.
  The drain row is not rewritten: the audit's per-attempt observation records
  the recovered drain and satisfies the shared recovery-readiness check.
  Retained workspaces can be removed explicitly under the
  [settled-binding disposition](#workspace-removal-after-binding-settlement).
- **Not covered.** A process that detached into its own session, was reparented
  and left the source and workspace roots before or during a sampling outage is
  outside the proof. The attestation covers the host and namespace, not that
  gap.
- **Platforms.** Linux non-root hosts do not record or prove native process
  owners, so the binding stays held there, current or legacy. On Linux as root,
  kernel threads started since the run have no readable executable, so a legacy
  settlement there is usually refused; macOS is the supported host for it.

The operator audit records the effective UID, reason and exact acquisition in
the host operation journal. For a binding fenced before any reference was
issued, recovery checks that the journal also has no provider receipt or other
unresolved operation. The confirmation and exact replay report
`settlement=never-reserved`; this path does not open the provider. A current
binding still requires native owner and drain proof. Legacy proof follows the
attestation procedure above. The command checks the original provider scope and
inspects the exact provider receipt. A missing receipt permits authenticated
cancellation. When the verified provider reports historical lookup unavailable,
`--allow-unknown '<justification>'` permits an audited attempt at cancellation.
An authoritative winning receipt or cancellation tombstone is still required.
The command fences the grant and releases the original guard if needed.
Task status, claimant, worktree, artifacts, and execution history remain
available for their existing lifecycle and inspection procedures.

The grant is revoked before any provider call. Every provider refusal of the
release therefore ends with the binding held and nothing released: a failed
release leaves the audit uncertain (`remote effect outcome is unproven`), and a
response that leaves the guard in place reports `provider guard release was
refused`. An installed provider can refuse the release three ways:

- `adhoc_reference_cancelled` at release: rerun the list. If the binding row is
  gone, follow step 5 above; otherwise it stays held for the provider's
  idempotent-release follow-up. This differs from `adhoc_reference_cancelled`
  when inspecting the original receipt, which permits cancellation.
- No active guard: an earlier release may have succeeded with only its response
  lost. Retry the identical request once; if it repeats, the binding stays held
  for the same follow-up. Do not force it.
- A competing hold owns the task: stop; the binding stays held for the operator.

Standard error announces `recover-binding operation_id=` before mutation.
With `--json`, a successful invocation writes one receipt object to stdout,
including the next policy step if the old claimant remains. A partial failure
identifies its operation and next command. Keep the original reason, digest and
attestation for exact retry. To add override authorization to an incomplete
audit, use the newly listed record digest and the original reason. A successful
retry returns the original receipt.

**Audited release after a timeout.** If ordinary recovery reports
`recovery identity uncertainty`, an operator who has checked the remaining
processes can accept that uncertainty for this guard alone. Use the
`record_digest` and `binding_revision` from the same recovery-list row.

```text
weft adhoc recover-binding <binding-id> --root <absolute-source> --expected-record <digest> --accept-unproven-drain --expected-revision <revision> --reason '<why release is safe>' --json
```

The grant must already be retired with a confirmed reservation and no
outstanding effects. The original dispatcher and runners must be absent.
Admission and signing each require a complete census on the original host
and boot. Only joined executions with the sampler fence described above
qualify. Conflicting PIDs must have readable later births outside the
identity tolerance and recorded groups. Live members, uncertain ownership,
other drain failures and stale fences keep the binding held. Neither
`--legacy-host-attestation` nor `--allow-unknown` can accompany this flag.

The provider must advertise `task_adhoc_audited_release`. Otherwise
`adhoc_audited_release_unsupported` leaves the guard held. Upgrade the
original provider and retry the identical command. The bundled weft-local
provider does not advertise this optional method. There is no fallback
to ordinary release. The signed request binds the original reservation
digest, owner, operator UID, reason and audit receipt. Only the matching
closed receipt confirms release. Keep the original arguments for replay
after interruption. Verify the row disappears and follow ordinary claim
policy before a fresh dispatch. The waiver leaves drain evidence, workspace
restrictions and same-run admission checks intact.

For a row that stays unproven, record the installed version, source and
runtime, full run and binding IDs, old epoch, binding and grant states,
operation ID if shown, and the exact refusal on the operator's task. Preserve
the retained evidence. Never hand-edit the host journal. The
[issuer rotation procedure](adhoc-issuer-context.md#rotation) verifies whether
the retired binding's epoch can now drain.

## Ad hoc recovery after an independent review crash

With weft-local, fix the cause of an engine crash and repeat
`weft tasks dispatch <id> --placement adhoc`. The failed run stays closed.
A new dispatch can start at `design_ready` once for the same pending design.
An immediate retry inside the failed run would leave no opportunity to repair
the reviewer environment. No manual status change or authorship waiver is
required. An ordinary blocked task or an unreviewed draft alone is insufficient.

The daemon advertises `daemon:adhoc-stage-recovery-v1` alongside the fresh
ad hoc entry capability. On a negotiated request weft-local correlates the
author publication, independent preparation, typed engine failure and release.
It maps that recorded stage against the active workflow. The shared
`workflowstate` case is `start-adhoc-review-crash-resume`. The host verifies
the original issuance and closed binding. Reserve rechecks the task version,
revision, author, workflow and unconsumed failure inside the claim transaction.
The approved implementation claim must match the designer.

The new run verifies the predecessor’s author record and imports the certified
output for the independent reviewer. A second crash reviewing
the same input ends with `STAGE_ENGINE_CRASH_REPEATED`. The original reserve
has consumed recovery, so another dispatch cannot repeat it.

### Start-state consumers

- CLI and MCP enter the dispatch service through daemon bindings. The
  pluginruntime resolver negotiates the request. The weft-local daemon
  bridge resolves the process and owns the mapping under ADRs 0009 and 0015.
- Only fresh, full ad hoc task dispatch in `prepareDispatch` requests this
  recovery. Pool enqueue, scheduler policy, provider submission rechecks,
  named placement, escalation redispatch, parked continuation, fix and
  reconciliation retain their existing entry rules.
- Range preparation and reserve both verify the range position.
  `plugins/weft-local/pluginserver/bridge_task_adhoc.go` wires `RangeStart`
  and `internal/service/task_adhoc.go` in that plugin rechecks it in
  `AdhocTaskCoordinator.step`. Neither selects crash recovery.
- The chosen cursor continues through workflow attachment, queue and worker
  context, execution and model bounds, gate scope and the runner's initial
  transition. Explicit recorded cursors keep their existing precedence.
