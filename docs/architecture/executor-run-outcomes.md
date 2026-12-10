# Executor run outcomes

What `executor.RunnerRuntime.Run`, `worker.WorkflowRunner.RunWorkflow` and
`worker.WorkerLoop.Run` return, who may report after them, and the related
runtime contracts in `core/executor`: phase observation, the two timeouts,
workspace teardown verification and the unwired credential scan. Most of these
rules were established by defects rather than by design review.

The lease side of the same run (renewal, loss, the terminal delivery window, the
completion lock) is in [worker-lease-lifecycle.md](worker-lease-lifecycle.md).

## Before you change this contract

The contract has callers outside `core/`, and a design review once missed one.
List every caller of `Run`, `RunWorkflow` and `WorkerLoop.Run` across the whole
repository (`core/`, `internal/`, `cmd/`, `plugins/`, `test/`), including tests,
before designing a change. When a nil return became a typed error for accepted
escalations, the approved design had not listed `internal/daemon/scheduler`'s
`Dispatch` adapter, which turned every non-nil error into a plain failure and
silently dropped the budget-exhaustion escalation. Four tests in
`internal/daemon/worker`, `internal/cli/workergates` and `test/integration` also
asserted nil after an accepted escalation.

Out-of-tree embedders are callers too. They vendor `core` by pseudo-version, so a
contract change reaches them only at their next pin bump, and their exit-code
mapping may need to change with it: an accepted pause for human review returns a
non-nil error. Name the required embedder change in the PR body.

Typed host process-observation failures preserve their cause and require inspection.
A lease with no workflow reports Fail; a workflow lease reports Escalate. Both
use the same RunFinalizer and retain workspace/result evidence independently of
terminal kind. The bounded neutral terminal diagnostic carries the trusted kind
and observed-process-tree scope; an escalation also retains its event diagnostic.
A confirmed report does not resolve missing process-drain proof or permit release.

## Run outcomes and refused terminal reports

`RunnerRuntime.Run` and `WorkflowRunner.RunWorkflow` return nil only after an
accepted Complete. Match their errors before deciding whether any fallback report
is appropriate:

- `TerminalReportError` carries `Report` (complete, fail or escalate) and wraps the
  original reporter cause. Match it **before context errors**. Acceptance was not
  confirmed, and uncertain delivery does not prove the backend made no write.
  Preserve available workspace and checkpoint evidence and issue no secondary Fail
  or Escalate.
- `ExecutionTimeoutError` (`errors.Is(err, ErrExecutionTimeout)`) means the contract
  timeout was reported with an accepted Fail. No secondary report.
- `HandledRunError` means other required non-success reports were accepted. No
  secondary report; do not log completion.
- `GateEvaluationRecoveryError` preserves material when audit delivery fails; it
  does not authorize a fallback report. WorkflowRunner uses it for every outcome;
  RunnerRuntime uses it for all evaluated outcomes, including aggregate
  passed/rejected verdicts for nonempty gate rosters (ADR 0012). An empty roster
  evaluates nothing and writes no verdict row. The workflow's private
  recovery error separately protects unavailable escalation delivery.
- `WorkspaceResultRecoveryError` means the workspace result owner could not
  validate delivery before success readiness. Match with `errors.As`. A managed
  workspace can report missing or moved refs, dirty work, or invalid identity.
  A built-in tmpdir can report uncovered workspace changes, an unavailable
  baseline check, or a saved checkpoint without a live baseline. An artifact
  file is covered only while it remains regular and its SHA-256 matches the
  digest recorded at its path after a validated store acknowledgment. The same
  acknowledgment covers the directories created by preparation for that attempt.
  A pre-Complete recovery error results in no success entry, Complete, or
  fallback report.
  The worker retains the workspace and checkpoint for inspection. Ordinary
  cancellation and lease-loss authority still apply. A late change found during
  tmpdir teardown retains the workspace and logs a cleanup error under the
  already acknowledged outcome. See [tmpdir recovery](worker-lease-lifecycle.md#built-in-tmpdir-recovery).
- A lease loss (`executor.LeaseLostError`) never authorizes a fallback report
  either: [worker-lease-lifecycle.md § Loss](worker-lease-lifecycle.md#3-loss).
- Remaining errors identify cancellation, invalid input or policy, or
  infrastructure failure. WorkerLoop retains fallback Fail for generic workflow and
  factory errors.

### Progress and workflow-state acknowledgments

Synchronous progress and workflow-state entry acknowledgment errors carry
`ProgressReportError` with `refused` (explicit rejection) or `unavailable` (no
usable acknowledgment). Both runners stop and submit one ordinary Fail; transient
unavailability ends the run and requires redispatch. An accepted Fail returns
joined `HandledRunError` and `ProgressReportError`; an unconfirmed Fail returns
`TerminalReportError` wrapping both causes. Match terminal delivery before context
errors; never report twice. The daemon adapter preserves that result through
internal delivery bookkeeping. Wire compatibility and producer evidence:
[daemon-stdio-protocol.md § Progress acknowledgments](daemon-stdio-protocol.md#progress-acknowledgments).

WorkflowRunner requires the neutral `WorkflowStateReporter` extension to
TaskSource: `EnterWorkflowState(ctx, token, from, state)`. An empty `from` means run
start; a nonempty `from` identifies an actually traversed edge, including a
self-loop. Entry acknowledgment precedes ordinary progress, engine execution and
gates, including intermediate gate-source states and returns for retry. Remaining
in a state for another progress report or engine attempt is not another entry. A
missing extension or a missing or mismatched wire echo is unavailable and uses the
same one-Fail path. There is no compatibility flag or success fallback.
RunnerRuntime has no workflow cursor and emits no entry; its base TaskSource method
set is unchanged. Bundled components must ship together; older producers do not
gain entry enforcement merely by updating their plugin.

### Cancellation

Worker fallback reporting excludes cancellation and deadline errors. Interrupted
workflow execution, engine creation or checkpoint resume returns the context error
without fallback Fail or Escalate and without deleting the checkpoint. Interrupted
resumes increment neither ResumeOK nor ResumeFail; no refusal counter or hook
applies. Match an actual `TerminalReportError` first, even when its cause is
cancellation: a report already attempted and refused remains a refusal.

### `WorkerLoop.Run` and the refusal hook

`WorkerLoop.Run` is a service-lifetime API. A refused terminal report fails the
task, not the worker: Run logs each refusal at ERROR and increments
`worker.GlobalWorkerMetrics.TerminalReportRefusedTotal` (snapshot key
`terminal_report_refused_total`), even without a checkpoint store, and keeps
polling. An ordinary nil shutdown therefore does not mean every task succeeded. An
embedder running one task per process has no loop to keep alive; it receives the
typed per-task error directly and ends the run. At shutdown, Run also names any
task whose prepared terminal outcome was not delivered
([worker-lease-lifecycle.md § Terminal delivery](worker-lease-lifecycle.md#4-terminal-delivery)).

Configure `WorkerLoop.SetTerminalReportRefusedHook` before Run to observe a
refusal. The optional hook receives an opaque task ID and a value copy of
`TerminalReportError`. An absent hook or a nil return continues polling; a non-nil
return stops polling, and Run returns that exact error after draining, even during
parent cancellation. Startup resume uses the same hook and continues to the next
checkpoint by default. The hook receives no reporter, lease token, store or worker
handle, and must not capture other capabilities to report or delete checkpoints.
Hooks may run concurrently, must return promptly, and must not call Run or the
setters reentrantly.

### Checkpoints after a refusal

Valid recovery checkpoints survive report refusal, and so do expired and corrupt
rows: a prune deletes only after its escalation is accepted, and only for a row whose
saved acquisition was bound first. A row without a complete acquisition identity,
including a missing token, is retained and refused before any report. Successful
pruning increments `PruneExpiredTotal` or `PruneCorruptTotal` in
`GlobalCheckpointMetrics`, independently of the ordinary post-report `DeleteTotal`.
No removal counter increments on a store-delete failure.

Manual recovery uses the [SDK operator recipe](../../core/executor/checkpoint_recovery.md).
The checkpoint TTL (`checkpointTTL` in `core/executor/checkpoint_shared.go`) is not
extended by a refusal: the window ends at the saved `ExpiresAt`. Checkpoints do not
record the refused report kind; the typed error and the log explain retention. A
later startup may retry a saved-token report within the TTL; automatic recovery
under another lease is outside this contract.

## `State()` is a phase observation

Both `RunnerRuntime` and `WorkflowRunner` preserve the workspace for
`HUMAN_REVIEW_REQUESTED`, `BUDGET_EXHAUSTED`, and `GATE_UNAVAILABLE` with the
`escalate` disposition. The escalation's `worktree_path` remains available for
human inspection; local redispatch provisions a fresh workspace.

`doCleanup` sets `StateCleanup` whenever it runs, including success, ordinary
handled failure and timeout. Preserving escalations skip cleanup: RunnerRuntime
ends at `StateReport` after an accepted escalation. Some cancellation and recovery
paths also skip cleanup. `State()` is not an outcome discriminator; use the returned
error.

## Timeouts: two limits, constantly conflated

| | where | what it bounds |
|---|---|---|
| `Contract.ExecutionTimeout` | the **lease contract**, enforced in `core/executor` | one engine execution |
| `SessionTimeout` | `internal/daemon/config.go`, yaml `session_timeout` | the daemon session |

Raising `session_timeout` does **not** lift the contract cap. State which one you
changed in any PR that touches either; conflating them produces a change that
appears to work.

The cap is configurable (`execution_timeout` in daemon.yaml). Enforcement guards on
a **positive** value, so a contract that omits the field stays **uncapped**. The
worker contract carries the selected executor's `execution_timeout`. Scheduler
runs enter this same worker path through Service pool placement; there is no
scheduler-local timeout wrapper, detached event drain or compensating reporter.
Daemon configuration requires a positive timeout before submission.
Configuration detail: [daemon-config.md § Settings re-read per dispatch](daemon-config.md#settings-re-read-per-dispatch).

## Workspace teardown: absence of the marker means do not verify

`doCleanup` calls `VerifyTeardown` only when the provisioner implements
`TeardownVerifier`. Every removing provisioner declares it with a `VerifiesTeardown`
method (grep for it in `core/executor` and `core/worker` for the current set); the
no-op ones deliberately do not.

**The default direction is load-bearing, not incidental.** Absence-means-skip supports explicitly non-removing provisioners. The former
scheduler LocalProvisioner has been removed; scheduler runs use worker provisioning. The opposite default would have
preserved the bug in a package outside the fixing change's scope: the unreachable
case is fixed by omission.

Do not "fix" the warning by deleting the check: an ephemeral workspace that fails
to clean up must still warn. The production types are pinned by negative
assertions, so adding `VerifiesTeardown()` to a no-op provisioner is a test failure,
on purpose.

`VerifyTeardown` uses `os.Stat`, not `Lstat`. Do not swap `Stat` for `Lstat` as a
drive-by: demonstrate a reachable dangling-symlink producer and prove the check with
a mutation first. Worktree removal follows Git's checked path
([worker-lease-lifecycle.md § Managed workspace](worker-lease-lifecycle.md#6-managed-workspace-persistent_project)).

## The credential-scan machinery is entirely unwired

`SetSecurityPolicy` has no production callers, so `r.securityPolicy` is always nil
and `verifyCredentials` short-circuits before scanning. `CredentialEnvVars` likewise
has no non-test caller. `VerifyNoCredentials`, `credential_scan.go` and the
accept-path check are all inert.

So a leaked ephemeral workspace leaks **repo content and task artifacts, not
injected credentials**: the askpass script writes to the OS temp directory and its
body is a `$GIT_TOKEN` *reference*, never the value. Whether to wire the scan or
delete it is a maintainer decision, not an agent's. It is still open.

## Related

- [e2e-capstones.md](e2e-capstones.md) — why a unit suite could not catch the
  dispatch-namespace defect
- [ADR 0014](../adr/0014-task-status-is-a-hint-at-enqueue.md)

## External-effect outcomes

Match `ExternalEffectRecoveryError` before ordinary engine errors: it means a
started managed invocation lacks settled observation evidence. Do not retry, report
a fallback failure, replay saved gates or clean the retained tree. The operator
should inspect the named local branch/worktree and configured external destinations
before separately authorizing recovery; automatic continuation never re-baselines
pending evidence. `ExternalEffectViolationError` and `ExternalEffectCheckError`
select one authorized escalation and return joined with `HandledRunError` on
accepted delivery. `TerminalReportError` still wins if that delivery is refused.
An unsupported named-result profile returns `ExternalEffectProfileError` before
engine entry. Ad hoc output uses `escalated`/3 for accepted violations/check errors
and `recovery_required`/7 for uncertainty, with explicit retained locations.
When a ref triggers a violation, the error names it as `ref=<name>` and the
escalation question and CLI `external_effect=` line show `ref="<name>"`. The
machine-readable reason, such as `remote_ref_created`, remains stable.

Observation scope is `configured_git_refs_v1`, not a guarantee against arbitrary
external service calls. Each pre/postcheck defaults to 30 seconds with 10 seconds
per endpoint, capped by the live parent context; invocation-local
`WithExternalEffectCheckOptions` controls both budgets for embedders and tests.
An engine attempt deadline does not consume a still-live parent's postcheck budget.
A refused pre-entry observation names its phase and failed read in the
outcome and escalation metadata. A timed-out required read also reports
`error_class=deadline` and the effective UTC deadline after applying phase,
endpoint and parent bounds.
Cancellation or loss never authorizes detached writes or a new report.

An advertisement delta whose target graph cannot be read completely from the
managed repository or a pinned local-file destination is attribution uncertainty.
On hosted remotes, missing local graphs return `EXTERNAL_EFFECT_RECOVERY_REQUIRED`
with `attribution_unavailable`, retain the workspace/checkpoint and block dependent
work. When the strict postcheck positively proves that the only unknown deltas
fail because their advertised target commits are absent from an intact local
object store (and neither retired-pack census uncertainty nor an incomplete
manifest applies), the recovery also carries `error_class=commit_target_absent`
and wraps `EffectCommitTargetAbsentError`. They do not pass through as foreign activity. Busy hosted repositories can
therefore still interrupt local-only runs. That includes another writer advancing
the run's base branch: it is no longer a violation by its old value, but on a
hosted remote its new commit is not held locally, so it is attribution uncertainty.
The observer never fetches missing
objects. Only its advertisement read uses the operator's system/global Git
configuration, selectors and credential helpers, with prompts disabled. After a
successful authenticated read, Git asks those helpers to approve (store) the
credential, as any `ls-remote` does. The configuration fingerprint includes
`credential.*` and `http.*` settings; engine credential restrictions are unchanged.
See [configured external-reference observations](runner-contract.md#configured-external-reference-observations).
Complete disjoint changes may settle `unchanged` even when the advertisements
change. `ignored_changes` counts all unattributed deltas. Observation events and
escalation metadata carry up to 64 examples as `unattributed_changes`, with ref
names and destination digests. The INFO log, escalation question and CLI
`external_effect=` line expose the names as `unattributed_refs`. The CLI uses a
quoted comma-separated list, including on a settled observation with disjoint
changes. Deltas whose attribution cannot be evaluated are counted in `unknown_changes`
and named, up to 64, as `unknown_ref_changes` in events and metadata and as
`unknown_refs` in the error, INFO log, escalation question and CLI line. That
includes deltas behind `attribution_unavailable`. A concrete associated violation alongside unreadable remaining evidence
retains its violation with `observation_incomplete=true`. Evidence-persistence
failures retain recovery precedence.

The built-in CLI engines also apply [cooperative launch safeguards and their accepted
residue](runner-contract.md#cooperative-engine-launch-safeguards). They preserve
local commits and credential-free fetch; they do not establish that a determined
engine cannot push or close the observer's known blind spots.
