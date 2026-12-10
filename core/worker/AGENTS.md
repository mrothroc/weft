# `core/worker` — orientation

`core/worker` **is** the worker engine: `WorkerLoop` (polling, lease handles,
renewal, fallback reporting, startup checkpoint resume) and `WorkflowRunner` (stage
and gate execution). It is part of the separate `core/` module: read
[`core/AGENTS.md`](../AGENTS.md) first.

Full docs:
- [worker-lease-lifecycle.md](../../docs/architecture/worker-lease-lifecycle.md) —
  grant, renewal, loss, terminal delivery, completion lock, managed workspaces.
- [executor-run-outcomes.md](../../docs/architecture/executor-run-outcomes.md) — what
  `Run`, `RunWorkflow` and `WorkerLoop.Run` return, and the refusal hook.
- [`core/executor/checkpoint_recovery.md`](../executor/checkpoint_recovery.md) —
  operator recovery of a retained checkpoint.
- [stage-execution-settings.md](../../docs/architecture/stage-execution-settings.md) —
  per-stage settings, session affinity, the run state record, stage ranges, pool
  refusal scope and revision feedback.
- [stage-artifact-hooks.md](../../docs/architecture/stage-artifact-hooks.md) and
  [independent-design-stage.md](../../docs/architecture/independent-design-stage.md) —
  declared stage outputs, the plugin hook and the independent reviewer stage.

## What bites

- **This package does not own terminal outcomes.** `WorkflowRunner` and
  `RunOnceExecutor` report through `executor.RunFinalizer`; `WorkerLoop.runTask`
  delegates to the same seam. The fallback body is in `run_once_body.go`.
  `LeaseHandle` delegates its confirmed-outcome latch to the finalizer;
  `TestNoTerminalCallOutsideFinalizer` scans this package too. A lease prepares
  exactly one report: there is no Fail-then-Escalate continuation.
- **The revision budget is per acquisition, across all stages and automatic gate
  rewinds** (`executor.RevisionBudget`); no local counters. Gate transport retries
  are free.
- **Changing the run-outcome contract has callers outside `core/`, including
  out-of-tree embedders.** List every caller of `Run`, `RunWorkflow` and
  `WorkerLoop.Run` across the repo, tests included, before designing; a reviewed
  design once missed one and silently dropped an escalation.
- **A refused terminal report fails the task, not the worker**; only the optional
  refusal hook stops the loop.
- **A lease loss never authorizes a fallback report, and the loser never cleans**,
  including partial allocations. Loss observers must return promptly and never wait
  on their own handle's retirement.
- **Never delete a checkpoint before its terminal report is confirmed.** Save and
  delete only through the `executor` metered helpers (AST-guarded), and build
  provisioning inputs only with `executor.ProvisionOptsFromLease`.
- **A timeout whose engine drain is unproven keeps its checkpoint and its typed cause.**
  Never collapse it to a bare `EXECUTION_TIMEOUT`; report the optional process-drain
  evidence so a declaring provider holds the slot. A positively drained engine reports
  one typed timeout and retires capacity as before:
  [runner-contract.md § Execution timeout and unproven process drain](../../docs/architecture/runner-contract.md#execution-timeout-and-unproven-process-drain),
  [worker-lease-lifecycle.md § Process-drain capacity ownership](../../docs/architecture/worker-lease-lifecycle.md#process-drain-capacity-ownership).
- **A forwarding wrapper must preserve every optional interface, including its
  absence** (`LeaseDecliner`, `WorkspaceRenewalRecorder`). Observe renewals on the
  original leaser; a workspace record-write failure never ends a renewed lease.
- **A determined outcome is delivered through `prepareWorkerTerminal`** inside the
  `executor.TerminalDrainBudget` window; only frozen reports defer shutdown, and
  Run names any task it could not deliver.
- **A stage resumes the session its `session_affinity` anchor recorded, never the
  previous stage's.** An `independent_of` stage gets a fresh session and must not write
  the anchor's. A session that cannot be resumed escalates; never start a fresh one in
  its place. Settings are re-passed on every invocation, resume included.
- **"Which stages a run cannot avoid" has one selector**, `executor.RequiredAdmissionStages`
  (start state plus stages the run cannot avoid). Legacy pool admission and the
  artifact-hook preflight of both placements use it, with a stage-entry backstop for the
  rest; add new conditions there, never a second scan of `def.States`.
- **Pool execution capabilities are per acquisition** (`RunOnceConfig.CapabilityFactory`),
  built after the bootstrap renewal and before provisioning; never a loop-wide slot.
- **Revision feedback travels in the lease's revision record** (`injectRevisionIntoLease`),
  including artifact-hook findings with severity. Engines see it only because the CLI
  prompt builders render it; a new feedback source joins that record, not a side channel.
