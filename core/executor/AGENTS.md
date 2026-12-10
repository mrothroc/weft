# `core/executor` — orientation

Read [`core/AGENTS.md`](../AGENTS.md) first: `core/` is a **separate Go module**, so
`go build ./...` from the repo root does not cover it.

This package owns the runtime (`RunnerRuntime`), the lease and terminal-report
types, checkpoints, and workspace provisioners. Most rules here were established by
defect, not design review. Full docs:

- [runner-contract.md](../../docs/architecture/runner-contract.md) — the terminal,
  retention and revision contract both runners and their callers follow.
- [executor-run-outcomes.md](../../docs/architecture/executor-run-outcomes.md) — the
  error contract of `Run`, the refusal hook, `State()`, the two timeouts, teardown
  verification and the unwired credential scan.
- [worker-lease-lifecycle.md](../../docs/architecture/worker-lease-lifecycle.md) —
  lease references, the terminal drain budget, checkpoint helpers and managed
  worktrees.
- [checkpoint_recovery.md](checkpoint_recovery.md) — the operator recipe for a
  retained checkpoint.
- [stage-artifact-hooks.md](../../docs/architecture/stage-artifact-hooks.md) — how
  declared stage outputs are collected after engine exit (`artifact_files_*.go`:
  no-follow opens, size limits, Linux and Darwin only) and handed to the plugin hook.

## What bites

- **One owner per runner rule, each guarded** (table in
  [runner-contract.md § Status](../../docs/architecture/runner-contract.md#status-implemented)):
  terminal reports only through `RunFinalizer` (`TestNoTerminalCallOutsideFinalizer`),
  the lease-wide budget only through `RevisionBudget` (`TestSingleRevisionBudgetOwner`),
  gate records only through `PersistGateEvaluation`. A guard failure means you added a
  second owner; route through the first instead of widening the guard.
- **One terminal report per lease.** Engine failure is one Fail (task `blocked`),
  budget exhaustion is one Escalate, escalation ends the lease, and a confirmed
  outcome beats a later lease loss. Never re-add a Fail-then-Escalate pair.
- **An empty gate roster writes no gate-evaluation row**: it is not an evaluated
  verdict, and the store rejects an empty gate name.
- **`Run` returns nil only after an accepted Complete.** Match
  `TerminalReportError` **before** context errors; it, `ExecutionTimeoutError`,
  `HandledRunError`, `GateEvaluationRecoveryError` and `LeaseLostError` all forbid
  a secondary report. `State()` is a phase observation, not an outcome.
- **`Contract.ExecutionTimeout` and `session_timeout` are different limits.**
  Raising one does not lift the other, and a non-positive contract value means
  uncapped. Say which one a PR changes.
- **`execution_timeout` caps the engine attempt, from launch to return.** The
  runners build the attempt with `ExecutionLaunchAttemptContext`. `executeAttempt`
  arms it right before `engine.Execute` and disarms it once the engine has returned
  and drained. The external-effect baseline and post-observation are outside it,
  bounded by `ExternalEffectCheckOptions` (`DefaultExternalEffectCheckTimeout`,
  `DefaultExternalEffectEndpointTimeout`). A stand-in `execFn` that launches
  nothing must arm the context itself. `ExecutionAttemptContext` still starts its
  timer immediately, for callers that run an engine directly.
- **Checkpoints: use `SaveCheckpointMetered`, `SaveWorkspaceCheckpointMetered` and
  `DeleteCheckpointMetered`;** build provisioning inputs with
  `ProvisionOptsFromLease`. Both are AST-guarded against bypass. A save of a loaded
  or changed checkpoint needs `ReissueCheckpointCommand`, and gate dispatch records
  invocation identity through `GateInvocationLedger`:
  [worker-lease-lifecycle.md § Checkpoints](../../docs/architecture/worker-lease-lifecycle.md#checkpoints-around-the-terminal-report).
- **Managed worktrees are opt-in and per lease** (`NewManagedWorktreeProvisioner`,
  `ScopeManagedLease`). The record is closed and versioned: quarantine what you do
  not recognise. Location and HEAD checks fail closed
  (`ValidateManagedWorktreeLocation`, `ResolveManagedSourceHead`). Never
  `RemoveAll` behind Git's back. Managed directories must be owner-only (0700),
  which `t.TempDir()` is not:
  [maintainer-guide.md § Verification traps](../../docs/maintainer-guide.md#verification-traps).
- **Absence of `TeardownVerifier` means do not verify, on purpose.** Do not add
  `VerifiesTeardown()` to a no-op provisioner (negative assertions pin it), do not
  delete the warning, and do not swap `Stat` for `Lstat` without a mutation proof.
- **The credential-scan machinery is unwired.** Wiring or deleting it is a
  maintainer decision.

## Related

- [ADR 0014](../../docs/adr/0014-task-status-is-a-hint-at-enqueue.md)
- [`core/worker/AGENTS.md`](../worker/AGENTS.md) — the consumer of every contract
  above
