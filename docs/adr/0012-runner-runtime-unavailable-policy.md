# ADR 0012 — RunnerRuntime records unavailable policy before disposition

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Status: Accepted (2026-09-20); operator-ratified 2026-09-20, for an internal task (AF) (deferred
from an internal task, PR #1125); applies the ADR 0011 contract to
the legacy RunnerRuntime and the synchronous transition callers.


> As-built update: Scheduler-specific caller references below describe the retired local path. The scheduler now submits through Service pool placement; workers retain this ADR’s unavailable/audit/finalizer rules. daemon.yaml mode/gate/root/budget keys are removed and refused; see daemon-config.md.

## Context and ownership

`core/executor.RunnerRuntime` is production code: `core/worker.WorkerLoop.runTask`
uses it for leases without a workflow, and the optional daemon gated pipeline
uses it through `internal/daemon/scheduler.RuntimeDispatcher.Dispatch`.
Previously gate errors failed the task and then escalated it; exhausted gate
retries used the same pair under `GATE_TIMEOUT`.

The neutral execution contract owns the shared `UnavailableDisposition`,
`ResolveUnavailableDisposition`, and `GateEvaluationRecord.MarkUnavailable` in
`core/executor/gate_unavailable.go`. Both runners already depend on this layer.
The helper delegates eligibility/classification and policy resolution to the
existing `core/gate` functions; it adds neither a classifier nor policy tokens.
Workflow state selection and escalation mechanics remain in `core/worker`.

## Decision

### The lease is the available binding context

A RunnerRuntime lease has `Contract.GateNames`, but no bound process edge,
`GateBinding`, or process definition. Thus there is no edge policy to recover.
`RunnerRuntime.unavailablePolicy` explicitly returns the absent token; only
`gate.ResolveUnavailablePolicy` chooses its default, currently `escalate`.
No policy contract/wire field is introduced. A real workflow continues to use
its actual binding through `WorkflowRunner.handleUnavailable`.

`RunGates` evaluates the whole name list and returns the first error without
structural attribution. RunnerRuntime retains one call per attempt, including
its existing retry semantics. It records **one row for the set** using
`strings.Join(Contract.GateNames, ",")` as `GateName`; this is not evidence that
every member ran. Diagnostic retains the original runner text, which may name
the failing gate. Per-name rows would fabricate evaluations of unattempted gates.

The record has schema version 1, a new evaluation UUID, task/engine/model and
one-based attempt. `FromState=gate`, `ToState=accept` name the runtime's actual
pending transition, not invented workflow states. `MarkUnavailable` is the one
place that fills outcome, policy action, reason, class, diagnostic and
`Passed=false`, including when policy permits continuation (ADR 0011).

### Replace the gate-error Fail-plus-Escalate pair

Ineligible errors now fail once (`GATE_ERROR`, retaining `PLUGIN_CRASH` spelling
when applicable), clean up, and do not escalate. Eligible errors must first
record through `GateEvaluationRecorder`. A missing recorder or failed write
returns typed `GateEvaluationRecoveryError` from `Run`, without Fail, Escalate,
or cleanup. This extends Run's error contract beyond cancellation: callers
must treat the returned error as a recovery signal, not successful handling.

After recording, pass continues to acceptance; fail reports one
`GATE_UNAVAILABLE` failure and cleans up; escalate pauses with
`GATE_UNAVAILABLE`, the WorkflowRunner question and disposition metadata, plus
`worktree_path` when available. The unavailable escalation does not call Fail
and preserves its workspace. The lease currently exposes only the absent policy,
so pass/fail actions are not configurable on RunnerRuntime by this change.

Gate retry exhaustion wraps both its sentinel and last cause with `%w`, allowing
an exhausted deadline to retain `evaluation_deadline` and enter this same path.
Parent cancellation remains cancellation. `EscalationReasonGateTimeout` and
its Fail switch arm are removed: no remaining production caller used them.
Non-gate failures (ack, provisioning, engine crash, revision budget) retain their
existing behavior and are outside this gate-error repair.

PR #1142 changed WorkflowRunner's terminal rejection/budget workspace handling,
not RunnerRuntime's. Existing RunnerRuntime budget/human-review cleanup remains
unchanged; only its new unavailable path gains preservation here.

### Recorder gap in the optional daemon pipeline

`internal/cli/pluginWorkerBackend.RecordGateEvaluation` sends
`worker_gate_evaluation`; the local plugin persists notes
`{"kind":"gate_evaluation","record":{...}}` in `.weft/sdlc.db`'s `task_progress`.
The optional daemon gated pipeline's `scheduler.LocalTaskSource` does **not**
implement that recorder. Its RunnerRuntime now returns a recovery error instead
of directly issuing Fail+Escalate for eligible unavailability, preserving the
workspace and writing neither an audit nor escalation row.

This is not end-to-end daemon recovery: `RuntimeDispatcher.Dispatch` converts
**every** returned runtime error into a `FailedEvent` described as
`runtime cancelled`, including this new recovery error. That caller and the
missing recorder are fenced follow-up work; this ADR does not claim the daemon
leaves task lifecycle untouched. The worker-loop RunnerRuntime caller logs the
returned error. Escalation delivery still uses RunnerRuntime's existing logged
TaskSource delivery behavior; this task does not redesign its acknowledgement.

### Synchronous callers refuse without inventing a lease

`transition.Run` returns an error with `%w`, preserving a supplied
`*gate.EvaluationError` for `errors.As`, and never returns `Accepted=true` on
that error. It owns neither an audit writer nor escalation. Release/design
callers refuse; embedded-storage protocol wrappers expose `GATE_FAILED` text,
not a Go error chain across the wire. `weft gate run` preserves its exit-5
`PLUGIN_UNAVAILABLE`/`provider_unavailable` refusal and now tells operators on
both surfaces to activate a declaring provider or dispatch a task where an
actual binding's `on_unavailable` policy can apply.

The bundled release transition map supplies deterministic `plan_review` and
`release_shipped`; design supplies deterministic `design_review_clean`.
`pluginserver.buildGateRegistry`, used by `workflows.transition`, constructs
acceptance checking without `WithStochasticVerifier`. No evaluator-unavailable
injection was found reachable through these synchronous CLI paths. The
`transition.Run` test injects a typed evaluator failure directly; the lease-less
CLI e2e observes unchanged `task_progress` count and unchanged escalation count
(or stronger, continued absence of `daemon.db`). This does not claim a live
remote evaluator was exercised through a transition CLI command.

### Route/class matrix

The table test drives the real workergates adapter, then compares the shared
recorded disposition with a real WorkflowRunner using a YAML binding for every
value from `process.AcceptedOnUnavailable()`.

The reachable cells are review.evaluate/unavailable (declared owner failure),
review.evaluate/unresolved (undeclared fallback failure), and
gates.evaluate/unavailable (declared catalog handler failure, including
UNKNOWN_GATE). **gates.evaluate × unresolved is structurally empty**: catalog
routing requires `GatesOwnerDeclares`, whereas unresolved requires neither owner
to declare. A test exhausts name membership, review presence and review claims
in the existing fakes to assert this boundary. No fourth cell is fabricated.
`allow_if_unresolved` passes only the unresolved review fallback cell.

## What this does not establish

- A configurable edge policy or per-gate error attribution on legacy leases.
- A recorder or recovery-event contract for daemon `gated_pipeline`.
- Remote/cloud audit durability, real provider behavior, or callable handlers
  merely from static declarations (ADR 0003).
- Lease-less policy application, a synthetic task, or fabricated audit/escalation.
- Changed behavior for existing RunnerRuntime non-gate Fail-plus-Escalate paths.
- Reuse of preserved workspaces on local redispatch; preservation supports
  inspection/recovery, and the current local path provisions a fresh workspace.


## Amendment — audit ineligible gate errors (2026-10-02)

Operator decision KB `a41fda64-a224-4f39-9283-691b45c7a1e5`, implemented by an internal task, supersedes the omission of an audit row for ineligible
gate-evaluation errors. Both WorkflowRunner and RunnerRuntime synchronously record these
through the same GateEvaluationRecorder used for unavailability before issuing their one
failure report. GateEvaluationRecord and its outcome constants in
core/executor/gate_evaluation.go are the canonical wire vocabulary; the additive
error_class field holds the structured error kind where supplied, an error-code fallback
otherwise, or the neutral unknown-error fallback. Diagnostic retains the evaluator
error. MarkError records outcome=error and passed=false with the existing
task/engine/model/attempt and evaluation identity. An evaluation error is neither a
passing verdict nor a rejected verdict and does not become an omega verdict sample.

The operator selected "still fails once and does not escalate, AS NOW". Coordinator
clarification KB `8993dcc2-556e-4170-8c3c-244d768b02ca` clarifies that GATE_ERROR in the
KB description was a paraphrase, not a reason-change decision. This amendment cites
operator-decision KB `a41fda64-a224-4f39-9283-691b45c7a1e5` and clarification KB
`8993dcc2-556e-4170-8c3c-244d768b02ca`; lifecycle unchanged governs. Failure reasons
remain unchanged: RunnerRuntime uses its existing GATE_ERROR / raw-crash PLUGIN_CRASH
selection; WorkflowRunner retains WorkflowFailureReason (WORKFLOW_FAILED / PLUGIN_CRASH)
through WorkerLoop. No normalization, relocation of lifecycle ownership, added retry, or
added escalation occurs. Eligible normalized provider crashes and non-gate failures are
unchanged; cancellation and progress acknowledgment retain their control-flow semantics.

This amendment also extends mandatory audit delivery to ALL outcomes already recorded
by WorkflowRunner. Its two passed/rejected sites now use the same write-or-recovery
helper as unavailable and the new error outcome; a missing recorder or failed write can
no longer be logged and ignored. Before any subsequent disposition, advance, retry or
pass checkpoint, audit acknowledgment must succeed. Otherwise
GateEvaluationRecoveryError preserves the last acknowledged task status and claim,
workspace and any existing checkpoint, with no terminal report. Earlier state/progress
acknowledgments stand. WorkerLoop already understands that error and gains no new
recovery mechanism. An unconfirmed write may already have committed; no automatic
duplicate/retry is introduced.

After an acknowledged error row, each runner follows its existing failure and cleanup
path. If subsequent terminal failure reporting is unconfirmed, existing
TerminalReportError handling prevents a second report and checkpoint deletion.
RunnerRuntime preserves its workspace; WorkflowRunner's generic-error cleanup precedes
WorkerLoop fallback reporting on the base and is not moved by this amendment. Plugin
task-status projection remains ADR0015's concern.

RunnerRuntime still has flat GateNames, no workflow binding or per-name attribution: one
aggregate row for the attempted set, not fictitious evaluations of every member.
WorkflowRunner uses the actual bound edge and existing one-based wire attempt.
RunnerRuntime passed/rejected row creation is out of scope for this amendment and
belongs to the backlog needs_design task "non-workflow leases record no passed/rejected
rows"; its history/metrics path is unchanged. No lease or audit is invented for
synchronous transition callers or the separate startup checkpoint-resume path.

The historical daemon-recorder gap above is no longer current: pluginSchedulerBackend
and scheduler.LocalTaskSource now supply the recorder, RuntimeDispatcher recognizes
typed recovery, and the gated daemon drains its events without replaying lifecycle
reporting. Its existing queue acknowledgment remains separate. This amendment
establishes local plugin durability and public tasks list_gate_evaluations readback
through tests; it does not assert remote/cloud backend or metric support. Out-of-tree
embedders must update their core pin and validate the additive error outcome and
recovery contract.

## Amendment — acknowledge aggregate verdict audits (2026-10-09)

This amendment supersedes only the earlier exclusion of RunnerRuntime
passed/rejected row creation. RunnerRuntime now requires acknowledgment of one
aggregate verdict row for a non-empty attempted gate set before history/metrics,
checkpoint, advance, rejection rerun or terminal disposition. Its real
gate-to-accept phases and one-based evaluation attempt are retained; no per-name
evaluations or workflow edges are fabricated. An empty roster evaluates nothing:
both production flat adapters initialize Accepted=true and evaluate only inside
their gate-name loops. This vacuous accept produces no aggregate verdict row;
RunnerRuntime continues its existing completion behavior without requiring a
verdict recorder. Non-empty rosters retain mandatory acknowledgment; service
validation and error/unavailable persistence are unchanged. An unavailable
outcome that permits continuation does not become a synthetic passed verdict.

Both runners use `core/executor.PersistGateEvaluation`, supplying their own
metadata. Missing/refused/uncertain delivery returns the existing
`GateEvaluationRecoveryError`, retaining evaluator and recorder causes without
retry or secondary reporting. Workflow audit accounting increments only after
acknowledgment. Audit failure prevents advancement and preserves the workspace
and existing checkpoint, including its saved expiry.

The already-recorded daemon recorder and informational-event supersession
stands. Eligibility, unavailable policy, failure reason selection, terminal
sequencing and startup-replay boundaries are unchanged by this amendment.

## Amendment — Runtime finalization and shared outcome ownership (2026-10-09)

RunnerRuntime now delegates terminal delivery and retention to
`core/executor.RunFinalizer`. Ordinary acknowledgment, provisioning (including
partial allocation), engine and credential failures select one Fail. Budget,
human, policy and unavailable-default escalation select one Escalate, ending the
acquisition. Refused or uncertain delivery holds recovery evidence without a
second report or same-run retry. This narrowly supersedes the Decision's non-gate
behavior exclusion, the corresponding exclusion under “What this does not
establish”, and the ineligible-audit amendment's statement that non-gate failures
are unchanged. Existing failure reason spellings are retained.

The ineligible-audit amendment's no-relocation scope is superseded only for
RunnerRuntime finalization and the shared lease outcome mechanism.
`core/executor.TerminalOutcomeLatch` is the single per-acquisition owner of
confirmation-versus-loss arbitration. Every LeaseHandle caller delegates to that
same instance, including unmigrated WorkflowRunner callers. Received acceptance
confirms the selected Runtime outcome once; subsequent loss is diagnostic.
Genuine preconfirmation loss remains authoritative and can withhold cleanup even
when a racing provider acknowledgment is received. Lease transport still owns
receipt bookkeeping, permits, renewal joining and the existing delivery window.
The legacy low-level continuation protocol is preserved for unmigrated callers.

RunFinalizer takes ownership of the existing bounded delivery window, using
TerminalDrainBudget and any earlier independent deadline. Local shutdown is
detached only after authorized readiness. Payloads, options, metadata and opaque
TaskSpec bytes are frozen before admission. TerminalReportError continues to
identify refused or uncertain submission; denied readiness submits nothing.
This cross-references current typed delivery rather than restoring the historical
log-only handling described in the daemon-recorder section.

Human and budget workspace preservation already shipped; it is preserved here,
not reintroduced. Accepted Escalate clears the execution checkpoint when
permitted and retains the workspace for inspection. Accepted Complete or Fail
requires checkpoint clearance and any managed disposition acknowledgment before
physical cleanup. Failed clearance holds legacy and managed workspaces alike.
Audit recovery, denied readiness, uncertainty and pre-preparation cancellation
hold available evidence. The daemon recorder/projection supersession stands.

WorkflowRunner, WorkerLoop and dispatcher terminal reporting/sequencing are not
migrated by this amendment. In particular the WorkflowRunner legacy cleanup
before fallback exception remains pending workflow/caller migration. Revision
counts and transport retries, unavailable eligibility and actual bindings,
truthful aggregate audit attribution and one-based evaluation attempts, and
saved-token startup replay within TTL are unchanged. Durable recovery under a
new acquisition and crash-wide at-most-once delivery remain separate work.


## Amendment — Workflow and caller finalization (2026-10-09)

WorkflowRunner and WorkerLoop fallback now use the same per-run RunFinalizer and
the LeaseHandle's existing TerminalOutcomeLatch. This narrowly supersedes the
ineligible-audit amendment's legacy workflow cleanup-before-fallback ordering,
its no-relocation scope for these callers, and the Runtime-finalization amendment's
pending workflow/caller migration and legacy continuation exclusions. Reasons,
unavailable eligibility/bindings and audit-before-action ordering remain unchanged.

Escalate ends the lease, including mixed human/automatic rejection. No later
ordinary engine, gate, audit or terminal report follows it. Confirmed E clears the
execution checkpoint when permitted and retains the workspace for inspection.
Ordinary workflow errors returned for caller Fail hold available workspace and
checkpoint until that same finalizer confirms F, clears the checkpoint and requests
cleanup. Refused/unknown delivery, audit recovery and denied readiness retain
evidence without fallback, retry or cleanup. This applies to legacy and managed
provisioners alike, including unavailable policy=fail.

All workflow reports and caller fallback take ownership of the existing bounded
detached terminal-delivery window. Prepared entry/progress notifications and the
sole report share frozen payloads, captured identity and the original deadline.
Only an authorized notification failure may replace the still-unsubmitted choice
with its prepared F alternative. LeaseHandle prepares exactly one report and no
longer permits low-level Fail-to-Escalate continuation. Confirmation-versus-loss
arbitration, permits, renewal joining and preconfirmation authority are preserved.

RuntimeDispatcher presents the finalizer's receipt and existing gate history as
informational events. It does not issue another report or infer acceptance from
runner phases. The already-closed daemon recorder gap and typed delivery
supersessions stand; no recorder or lifecycle replay is recreated.

Revision limits/counts, checkpoint dehydration and terminal dehydration payloads,
saved-token startup replay within TTL, and the separate durable recovery boundary
are unchanged. This amendment introduces no new acquisition recovery or provider
idempotency mechanism.

## Amendment — one acquisition-wide revision allowance (2026-10-10)

Both runners now use `core/executor.RevisionBudget` as the sole owner of
rejection-induced engine rerun credits. This narrowly supersedes the Runtime and
Workflow finalization amendments' statements that revision limits/counts remained
unchanged. It does not alter the selected terminal operation, reason codes,
unavailable classification or bindings, audit acknowledgment, detached delivery,
confirmation-versus-loss precedence, or workspace/checkpoint retention.

The effective limit is the nonnegative contract limit. Every admitted extra engine
execution requested by a work rejection or later auto rewind spends one credit;
forward work and transport retries spend none. Exhaustion selects one existing
budget escalation through RunFinalizer without admitting the denied rerun.
Completion, escalation and runner-created dehydration display reruns used rather
than a stage number or the final rejection's one-based evaluation attempt. The
negotiated budget field remains unchanged. Auto rewind feedback reaches the next
execution through the existing spec-injection machinery, including ungated targets.

The revision and retry contract in `docs/architecture/runner-contract.md` is the
canonical boundary. Checkpoint fields and saved TTL are unchanged; legacy
RetryCount is retry metadata, not validated revision usage. Startup replay stays
gate-only under the saved acquisition and does not initialize unknown engine
continuation accounting. Versioned continuation/new-acquisition recovery remains
separate work.
