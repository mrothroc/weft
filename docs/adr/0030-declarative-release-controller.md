# ADR 0030 — A declarative release controller

Status: Proposed

## The model

As in Kubernetes, a generic controller reconciles observed and desired
state. The host never reads status names. It dispatches only subjects
the storage owner declares actionable through
`daemon:reconcile-actions-v1`.

In weft-local, the release plan declares desired state. Moving the release
to `in_progress` authorizes dispatch of eligible tasks toward `deployed`.
This amends the one-shot opt-in rule in [ADR 0029](0029-owner-declared-reconciliation-actions.md)
for those releases. Manual `--apply` stays one-shot.
[ADR 0028](0028-report-only-reconciliation.md) still governs report-only inquiries.

Run `weft reconcile --watch --kind release --id RID --target deployed`
in the foreground with weft-local. Each pass observes the entity, runs
and Git history and takes at most one ready action. The reconcile loop is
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

## Ownership

| Layer | Responsibility |
| --- | --- |
| Core | Neutral reconciliation and action types, the prerequisite evidence protocol and `ManagedWorktreeConfig.StartCommit`. |
| Host | Watch loop, historical quiet-mirror lock and refresh (superseded by the [ad hoc private store](../architecture/adhoc-private-store.md)), Git ancestry proof, base pinning, backoff, quarantine, quotas and reporting. |
| weft-local plugin | Actionable subjects, task dependency closure, completion evidence and the claim-time recheck. |

Core keeps entity kinds and subjects opaque in `core/reconcile` and
provides the worktree pin in `core/executor`. Add an optional capability,
`daemon:reconcile-prerequisites-v1`, in `core/plugin/daemonproto`. For an
action's subject at the observed revision, the owner returns each
prerequisite's delivered commit or marks its evidence missing.
Only an explicit empty list means no prerequisites.

The host negotiates both capabilities with the pinned owner. Missing
support blocks watch dispatch. Report-only inquiries remain available.
Register host-owned `.weft/daemon.db` controller tables and their schema
directory in [`tools/lint-table-ownership`](../../tools/lint-table-ownership/main.go).

weft-local's [`ReleaseActions`](../../plugins/weft-local/embeddedstorage/reconcile_actions.go)
selects members for a `release_shipped` completeness finding.
At claim, [`checkReconcileReserve`](../../plugins/weft-local/internal/service/reconcile.go)
already checks the gate, the `in_progress` to `deployed` edge and current
eligibility. Extend it to recheck prerequisite evidence.

## Readiness probe

On 2026-12-31 storage marked the dependency-refusal fix complete about an
hour before PR #286 merged. Its dependent could have run without the fix.
Even after merge the dispatch clone could be one commit behind.

The host enforces the historical [quiet-mirror rule](../../internal/mcp/docs/executor-adapters.md), superseded by the [ad hoc private store](../architecture/adhoc-private-store.md).
Never refresh during a run. Lock the private mirror and enrolled clone
exclusively. Verify all runs have drained, including manual runs, even
after a crash. Fetch the authoritative default branch into
the mirror and fast-forward the clean clone. Require upstream tip,
mirror and clone HEAD to agree on commit T.

For each direct and indirect prerequisite, weft-local matches the current
completion to its signed receipt and confirmed run result using the evidence
join in [`taskReviewRun`](../../plugins/weft-local/internal/service/task_code_binding.go).
The plugin supplies the delivered heads. The host proves each is an
ancestor of T in complete Git history with replacement objects disabled.
A negative result means `waiting_for_merge`. Missing or ambiguous
evidence or a Git error means
`integration_unproven`. Both block dispatch.

The host freezes T and the proof in admission and the signed reserve condition.
Extend [`PreparedDispatch.provisioner`](../../internal/daemon/dispatch/adhoc_execution_contract.go)
to set `ManagedWorktreeConfig.StartCommit` to T. Refuse launch unless
the worktree base and initial HEAD both match T.

## Actions and idempotency

Keep [`reconcile.Act`](../../core/reconcile/act.go) neutral. Preflight the full plan,
then admit only the first ready agent dispatch in owner order through
`submitReconcile` and `dispatch.Service` with `adhoc` placement.

Keep ADR 0029's durable `reconcile:v1:` key based on the unfiltered plan
revision and subject. Polls and restarts never create new occurrences.
Skip verified successes. Recover uncertain outcomes by original key and
run before admitting more work, even if the roster changes.

## Failure and quotas

The host models per-subject backoff on the kubelet's `CrashLoopBackOff`.
Persist failure streaks, retry deadlines, quarantines and quota usage in
`daemon.db`. Start at one minute, double on failure and quarantine after
three failures. Operators clear quarantine via a host command after review.
Automatically retry only proven pre-admission refusals.
A failed run needs a new owner-declared occurrence
after settlement. Let healthy siblings proceed. Stop when all otherwise
ready subjects are quarantined or three consecutive observations fail.
Ignore waits and replays when counting failures.

Apply Kubernetes-style `ResourceQuota` per watched entity (a release in
weft-local). Default to one concurrent run and 480 engine minutes per day.
Reserve the whole-run timeout durably
once per key at admission. Enforce it across stages and retries. Release
capacity and unused minutes only after confirmed settlement and drain.
Wait if either limit would be exceeded.

## Observability

Report owner-supplied state, observed base, blocking prerequisite, wait
reason, next retry, quarantines, quota usage, admission key and run outcome
in text and JSON.

## Pausing

In weft-local, move the release out of `in_progress` (back to `planned`)
or stop the controller. Outside `in_progress`, weft-local declares no
actions. The controller idles on its next observation. The claim-time
recheck rejects stale plans without a separate consent record.
Already claimed work drains normally.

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
| Local controller | Bump the core version for the new `daemonproto` contract. Add weft-local evidence and claim checks. Ship the host loop, probe, pinned dispatch, reports and quotas. Stop on first failure. | Pass the walking skeleton and pause control. Refuse watch dispatch without the new capability. |
| Failure isolation | The host adds durable backoff, quarantine, a clear command and a stop on widespread failure. | Restart during backoff. A healthy sibling runs, repeated failures trigger quarantine and an all-failing release stops within quota. |
