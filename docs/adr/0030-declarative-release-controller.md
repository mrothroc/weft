# ADR 0030 — A declarative release controller

Status: Proposed

## The model

The release plan declares the desired state. As in Kubernetes, a controller
works to make observed state match that plan. Moving a release to
`in_progress` authorizes the controller to dispatch its tasks under the
same approval agents use today. This amends the one-shot opt-in rule in
[ADR 0029](0029-owner-declared-reconciliation-actions.md) for those releases.
Manual `--apply` stays one-shot.
[ADR 0028](0028-report-only-reconciliation.md) still governs report-only inquiries.

Run `weft reconcile --watch --kind release --id RID --target deployed`
in the foreground. Each pass compares the release, runs and Git history
with the plan and takes at most one ready action. The reconcile loop is
level-triggered. Events only wake it early. Periodic observation catches
missed events and merges that never change storage.

## Where the loop belongs

Have [`runReconcile`](../../internal/cli/reconcile.go) repeat
[`App.Reconcile`](../../internal/app/reconcile.go). Each call checks that
the pinned daemon owns storage and runs [`Inquiry.Observe`](../../internal/daemon/reconciliation/report.go)
before [`Inquiry.Apply`](../../internal/daemon/reconciliation/apply.go).
Share the locks and signal handling from
[`runPreparedScheduler`](../../internal/cli/daemon_scheduler.go)
to exclude competing schedulers on the same project or local store.

[`weft scheduler start`](../../internal/cli/scheduler.go) also polls.
Under `daemon:scheduler-frontier`, [`pluginSchedulerBackend.Recompute`](../../internal/cli/daemon_scheduler_plugin_backend.go)
caches frontier IDs and [`SubmitSchedulerWindow`](../../internal/daemon/dispatch/scheduler_pass.go)
leases work for [pool enqueue](../../internal/daemon/dispatch/enqueue.go).
Extending it would require translating owner declarations into leases and
carrying the pinned base through the queue to a worker. A standalone
controller would duplicate reconciliation's owner checks and admission path.

## Readiness probe

On 2026-12-31 storage marked the dependency-refusal fix complete about an
hour before PR #286 merged. Its dependent could have run without the fix.
Even after merge the dispatch clone could be one commit behind.

Follow the [quiet-mirror rule](../../internal/mcp/docs/executor-adapters.md).
Never refresh during a run. Take exclusive access to the private mirror
and enrolled clone and verify all users have drained, including manual
runs, even after a crash. Fetch the authoritative default branch into
the mirror and fast-forward the clean clone. Require upstream tip,
mirror and clone HEAD to agree on commit T.

For each direct and indirect prerequisite, weft-local matches the current
completion to its signed receipt and confirmed run result using the evidence
join in [`taskReviewRun`](../../plugins/weft-local/internal/service/task_code_binding.go).
Prove the delivered head is an ancestor of T in complete
Git history with replacement objects disabled. A negative result means
`waiting_for_merge`. Missing or ambiguous evidence or a Git error means
`integration_unproven`. Both block dispatch.

Freeze T and the proof in admission and the signed reserve condition.
Extend [`PreparedDispatch.provisioner`](../../internal/daemon/dispatch/adhoc_execution_contract.go)
to set `ManagedWorktreeConfig.StartCommit` to T. Refuse launch unless
the worktree base and initial HEAD both match T.

## Actions and idempotency

Only the storage owner's `daemon:reconcile-actions-v1` declarations qualify.
weft-local's [`ReleaseActions`](../../plugins/weft-local/embeddedstorage/reconcile_actions.go)
selects members for a `release_shipped` completeness finding.
Keep [`reconcile.Act`](../../core/reconcile/act.go) neutral. Preflight the full plan,
then admit only the first ready agent dispatch in owner order through
`submitReconcile` and `dispatch.Service` with `adhoc` placement.

Keep ADR 0029's durable `reconcile:v1:` key based on the unfiltered plan
revision and subject. Polls and restarts never create new occurrences.
Skip verified successes. Recover uncertain outcomes by original key and
run before admitting more work, even if the roster changes.

## Failure and quotas

Use Kubernetes-style `CrashLoopBackOff`. Persist consecutive failures per
task. Start backoff at one minute, double it on failure and quarantine
after three failures until operator review. Automatically retry only proven
pre-admission refusals. A failed run needs a new owner-declared occurrence
after settlement. Let healthy siblings proceed. Stop when all otherwise
ready tasks are quarantined or three consecutive observations fail.
Ignore waits and replays when counting failures.

Model release quotas on Kubernetes `ResourceQuota`. Default to one concurrent
run and 480 engine minutes per day. Reserve the whole-run timeout durably
once per key at admission. Enforce it across stages and retries. Release
capacity and unused minutes only after confirmed settlement and drain.
Wait if either limit would be exceeded.

## Observability

Report the observed release state and base, blocking prerequisite and wait
reason, next retry, quarantines, quota usage, admission key and run outcome
in text and JSON.

## Pausing

Move the release back to `planned` or stop the controller. The next
observation stops new dispatches. Already claimed work drains normally.
weft-local's [`checkReconcileReserve`](../../plugins/weft-local/internal/service/reconcile.go)
already rechecks release eligibility
at claim, so stale plans need no separate consent record or withdrawal fence.

## Walking skeleton

Use a real local release where A blocks B and B blocks C. Complete A in
storage without merging it. Two passes must admit no B. Merge A without
a storage event, leaving the clone one commit behind. Across duplicate
passes and a restart, B must launch exactly once at the merge commit.
Move the release out of `in_progress` before merging B. After the merge,
C must never dispatch. In a control still `in_progress`, C dispatches once.

## Deliberate exclusions

The controller never forces dispatch, approves gates, advances the release,
pushes, merges or deploys. Support only ancestry-preserving local deliveries.
Rewritten history needs separate proof of integration.

## Follow-up slices

| Release | Scope | Acceptance test |
| --- | --- | --- |
| Local controller | Ship the loop, probe, pinned dispatch, reports and quotas. Stop on first failure. | Pass the walking skeleton including restart and the pause control. |
| Failure isolation | Add durable backoff, quarantine and a stop on widespread failure. | Restart during backoff. A healthy sibling runs, repeated failures trigger quarantine and an all-failing release stops within quota. |
