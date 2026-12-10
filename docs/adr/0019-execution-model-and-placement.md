# ADR 0019 — Execution model: work is always an agent running a plugin workflow; placement varies

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator decision KB `82b8622c-7857-45ed-9fee-7620e16382eb`.
  Amended 2026-10-20 ([Amendment 1](#amendment-1--a-self-hosted-fleet-placement-and-a-new-order)):
  a self-hosted fleet placement and a new release order.
- **Date:** 2026-10-06
- **Decider:** operator ruling, recorded by the documentation lane
- **Related:** [ADR 0009](0009-active-project-workflow-dispatch.md) (dispatch
  resolves the active workflow), [ADR 0010](0010-worker-no-provider-fails-closed-per-binding.md)
  (worker gate routing), [worker-lease-lifecycle.md](../architecture/worker-lease-lifecycle.md)

The operator decision's title, verbatim except for one name: *"Execution model:
work is always an agent running a plugin workflow; placement varies (managed
worker, cloud remote-worker dispatch, ad hoc, cloud ephemeral jobs)"*. The
decision names the hosted provider plugin's remote-worker control plane by its internal
product name; public docs refer to it by role.


> As-built update: The scheduler conversion described as transitional below is complete: frontier grants enter dispatch.Service with pool placement, and only the worker executes the workflow. The local scheduler dispatcher and adapters have been removed.

## Context

Today the same request ("run this task") takes different code paths depending on
how it is issued, and only one of them runs the task's workflow:

- a managed worker that leases from the local queue runs the full plugin workflow;
- the scheduler's in-process path runs flat gates with no workflow;
- MCP `daemon run` makes a blocking, raw executor call;
- `weft tasks dispatch` is the same operation as MCP `daemon enqueue`.

So whether a dispatched SDLC task gets its design-then-implement workflow depends
on where it happens to execute. The decision removes that divergence.

## Decision

**The operator dispatches a task. Wherever it is placed, an agent runs that task's
plugin workflow, with its stages and gates.** For a `needs_design` task that means
design, then design review and approval, then implementation. Where the engine
supports it, one engine session carries the design context into implementation.
Engine, model and effort are chosen per stage. The coordinator only gates and
merges results.

**Placement is a choice, not a different code path.** The placements are:

- a managed worker on the local queue;
- the hosted provider plugin's remote-worker dispatch to registered workers;
- ad hoc runs;
- cloud ephemeral jobs through the hosted provider plugin.

Each one runs the same guarded workflow run.

## Status at main 69b544608

**Works today.** A managed local worker leases dispatched tasks and runs the
workflow through `core/worker.WorkerLoop` → `WorkflowRunner`. It has:

- lease safety: rolling renewal, generation fencing, and execution stopping on loss;
- parallel leases in per-lease managed worktrees;
- bounded terminal delivery;
- completion-lock reclaim;
- escalation plus redispatch.

The end-to-end proofs are `TestWorkerPathConcurrencyCapstone`
(`test/e2e/capstones/worker_path_concurrency_capstone_test.go`) and
`TestWorkerPathConcurrencyComposed`
(`plugins/weft-local/pluginserver/bridge_daemon_concurrency_composed_unix_test.go`).
Mechanism: [worker-lease-lifecycle.md](../architecture/worker-lease-lifecycle.md).

**Not yet:**

- The scheduler's in-process path (`internal/daemon/scheduler/runtime_dispatch.go`,
  `RuntimeDispatcher`) runs `executor.RunnerRuntime`. That is a flat gate pipeline
  with no workflow.
- MCP `daemon run` (`internal/mcp/daemon_run.go`, `DaemonTool.handleRun`) is a
  blocking, raw executor call with no task lifecycle.
- Engine and model are fixed per lease: `TaskLease.RequiredEngine` and
  `TaskContract.Model` in `core/executor/runtime.go`. Nothing is chosen per stage.
- There is no design-to-implementation engine-session continuity.
- Design store and review are not reached through plugin hooks inside the run. An
  executor sandbox (for example a codex sandbox) cannot authenticate to weft
  itself.
- `weft tasks dispatch` (`internal/cli/tasks_dispatch.go`) reuses the MCP enqueue
  implementation, so dispatch goes to the active plugin's queue. With the hosted provider
  plugin active that is its remote placement. Dispatching to a local managed worker
  therefore needs a project whose active plugin is the bundled weft-local.

## Roadmap

Amendment 1 replaced the original order (D → E → F, with the cloud release G
after D). The releases, in delivery order:

| Order | Release | What it closes |
|---|---|---|
| 1 | Ad hoc orchestration | Per-stage engine, model and effort; engine-session continuity by declared affinity; design store and review through plugin hooks; an independent design-review stage; dispatching a chosen range of stages |
| 2 | Unified dispatch (D) | One guarded workflow run path for every placement; the scheduler becomes a dispatch producer |
| 3 | Self-hosted worker fleet | Core-owned queue and lease authority; an OSS control plane that workers reach over the network |
| 4 | Run event log v1 (F; operator decisions KB `361d704c`, `206e9033`) | The run log; resume from the log |
| 5 | Stage execution (E) | Context transfer when the engine changes; the engine credential boundary; one dispatch surface |
| 6 | Cloud worker engine parity and unified placement in the hosted provider plugin (G) | Cloud jobs and the hosted control plane |

The hosted provider plugin's own ad hoc support for cloud-stored tasks follows release 1.

## Consequences

- A new placement must run the plugin workflow through the shared run path. A
  placement-specific shortcut (flat gates, raw executor call) is a regression
  against this decision, not an option.
- The scheduler's `RuntimeDispatcher` and MCP `daemon run` are transitional. Until
  release D lands, documentation must not claim that every dispatch runs its
  workflow. The README and [architecture.md](../architecture.md#dispatch-and-placement)
  say which path does.
- Per-stage engine selection changes the lease and contract shape (release E).
  Out-of-tree embedders and the hosted provider plugin must adopt it together with the host,
  as for every core contract change.
- The coordinator's role narrows to gating and merging. Work that today needs the
  coordinator to drive design and implementation as separate dispatches becomes
  one dispatch.

# Amendment 1 — a self-hosted fleet placement and a new order

- **Status:** Accepted; operator decision KB `c291c274-d807-4668-8a17-04455a600275`
- **Date:** 2026-10-20
- **Decider:** operator ruling
- **Amends:** the placement list in § Decision and the order in § Roadmap

## Context

The original placement list has no way for an OSS user to run work on more than
one machine. A managed worker leases from the local queue, and that queue lives in
the bundled SDLC plugin's store, so every worker must share one machine's file.
The only remote placement is the hosted provider plugin's. A worker that asks to be remote
while the daemon owner is local is refused. Workers, dispatch and lease authority
are a core capability that plugins enhance (KB
`d02a9ca3-257c-4756-983d-6f72838e582b`). A placement that only a plugin can offer
contradicts that.

## Decision

**Placements.** The placement list becomes:

- an ad hoc run of a task, or of a chosen range of its workflow stages, with every
  gate in that range enforced;
- a managed worker on the local queue;
- **a self-hosted fleet:** the operator's own workers on one or more machines,
  leasing from an OSS control plane they reach over the network, with no cloud
  service involved ([ADR 0025](0025-self-hosted-worker-fleet.md));
- the same self-hosted workers through the hosted provider plugin's hosted control plane, so
  they need no direct network path to the operator;
- cloud ephemeral jobs through the hosted provider plugin.

Each one still runs the same guarded workflow run. An OSS user gets "send a job,
it runs on my hardware" bounded only by their own workers' capacity.

**Ownership.** The queue and lease authority move into core, out of the SDLC
plugin. The SDLC plugin keeps task state, the workflow and its gates. The release
that delivers the fleet decides the control-plane protocol, worker authentication,
and how workspaces reach workers and results return. Its own ADR records those
decisions.

**Order.** Ad hoc orchestration ships first, then unified dispatch (D), then the
self-hosted fleet. After those come the run log (F), stage execution (E) and the
cloud release (G). § Roadmap lists them.

**Amendment 1 sequencing note (2026-12-04, KB `4df03821`).** Publish the named
placement-provider contract in a parallel release, including promotion of the
public worker codec subset. Hosted engine parity and service rollout stay in G.
The fleet retains its separate default-pool authority cutover. Design review
session `91ee0a60` approved the contract in [ADR 0020](0020-run-identity-and-dispatch-placement.md).

## Why this order

The project that builds weft is limited by one machine's capacity, so the order
follows what relieves that limit soonest:

1. Ad hoc runs with enforced gates let the orchestrating session spend its tokens
   on gating and merging. Design, approval and implementation run inside the
   dispatched run.
2. A LAN fleet puts spare machines to work.
3. Cloud jobs come when scale actually requires them.

Ad hoc orchestration ships before the run log. Session identifiers that the earlier
plan kept in the log are kept in the run's own state record until the log exists.
Context transfer between different engines derives from the log, so it stays with
stage execution.

## Consequences

- "Remote" no longer implies "cloud". A worker's remote intent is refused only when
  no OSS control plane is configured.
- Moving the queue out of the SDLC plugin is a storage change. Existing queued rows
  migrate, or the upgrade refuses with an actionable message.
- A placement that only a plugin can provide is not a core placement. The hosted provider
  plugin adds a hosted control plane and hosted workers on top of the core path.
  It does not replace that path.
