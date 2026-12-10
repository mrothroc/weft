# Daemon Scheduler Protocol (v10.0 P4 T1b)

> Deep-dive on the scheduler-frontier slice. For the full `daemon` component
> protocol (worker, retry, lock, gates, preconditions, task-id lifecycle) and
> the cross-cutting invariants, start at
> [architecture/daemon-stdio-protocol.md](architecture/daemon-stdio-protocol.md).

The host daemon **scheduler mode** drives task dispatch by computing an
eligibility frontier across the task dependency graph, leasing the next eligible
task, and dispatching it. Before P4 this composition lived in-process in
`internal/cli/daemon_runtime.go::defaultDaemonRunner`, wiring two
`plugins/weft-local` types directly into the host `daemon.DaemonDeps`:

- `weftlocal.NewSDLCQueueProvider(...)` — satisfies the neutral `daemon.Queue`
  interface; its `Lease(FrontierWindow)` does dependency-aware frontier discovery
  (`scheduler.SelectWork` over `ListAllOpenWork` / `ListWorkForScopes`) plus
  a claim.
- `weftlocal.NewSDLCScopeProvider(...)` — satisfies the neutral
  `daemon.ScopeProvider`; drives the release-dependency frontier.

The **scheduler protocol** moves that composition behind the host↔plugin stdio
boundary so the host scheduler daemon becomes a domain-neutral driver. The
plugin runs frontier discovery, dependency-aware selection, the claim, and
**inline hydration** plugin-side; the host gets a fully-hydrated,
orchestration-decided work item over the wire.

This is distinct from the **worker protocol** (`worker_*`, T1): the worker model
drains a pre-`Enqueue`d `task_queue` SQL table (explicit queue, task spec frozen
at enqueue). The scheduler has no enqueue step — eligibility is computed live
across the graph at lease time.


> As-built update: The local gated/simple execution and daemon Orchestrator composition described below are historical. The current scheduler uses scheduler_lease v2 acquire/resolve plus scheduler_dispatch_contract, scheduler_dispatch_transfer, scheduler_dispatch_reconcile and scheduler_dispatch_cancel through the single Service. It preserves lease decision versus execution separation; workers evaluate workflow gates and own the terminal report. See architecture/daemon-stdio-protocol.md and architecture/daemon-config.md.

## Component and methods

All methods are served on the **`daemon`** component (alongside `daemon.enqueue`
and the `worker_*` methods). The plugin handlers live in
`plugins/weft-local/pluginserver/bridge_daemon_scheduler.go`; the host neutral
client lives in `internal/cli/daemon_scheduler_plugin_backend.go`
(`pluginSchedulerBackend`, which implements **both** `daemon.Queue` and
`daemon.ScopeProvider`).

### Conventions

- Times are RFC3339Nano strings (`json.Marshal` of `time.Time`).
- Durations are integer **nanoseconds** (`json.Marshal` of `time.Duration`) — same
  convention as the worker protocol's `lease_timeout`.
- Errors are `transport.ProtocolError{code, message}`. Sentinel mapping:
  - `NO_WORK` → `daemon.ErrNoWork`
  - `LEASE_CONFLICT` → `daemon.ErrLeaseConflict`
  - `LEASE_NOT_FOUND` → `daemon.ErrLeaseUnknown`
  - everything else → `INTERNAL` (passed through)

### `scheduler_lease` (daemon.Queue.Lease)

Runs frontier discovery + dependency-aware selection + claim, then hydrates the
chosen task inline.

```
req:  {"window": {"ids": ["rel-1","rel-2"]}}   // ids omitted/empty => all-open-tasks scope
res:  {
        "lease_token": "lease-task-2-1",
        "item": {
          "key": "task-2", "kind": "weftlocal.sdlc-task", "priority": 2,
          "payload": { ...HydratedWorkPayload v2 (below)... },
          "metadata": {"task_id":"task-2","release_id":"rel-1","payload_schema":"weft.scheduler.hydrated_work.v2"}
        },
        "expires_at": "2026-...Z", "attempt": 1
      }
errors: NO_WORK, LEASE_CONFLICT, INVALID_PARAMS, INTERNAL
```

On a hydration failure **after** the claim, the plugin rolls back — it releases
the task claim and drops the volatile lease (it does **not** `MarkFailed`, since a
transient hydrate error must not strand the task in a terminal failed state) —
then returns `INTERNAL`.

#### Selection excludes redispatched tasks (the adoption asymmetry)

The scheduler lease path performs **no** `AdoptRedispatchClaim`, and that is a
consequence of selection rather than a missing step. Redispatch reopens a task
to `in_progress` with its claim held by the sentinel
`daemonproto.RedispatchClaimant`, and the frontier computation the scheduler
selects from excludes that state twice over: the plugin's dispatchable-status
map (`plugins/weft-local/queue_listing.go` `sdlcDispatchableStatuses`) admits
only `todo` and `ready_for_implementation`, so `in_progress` is not dispatchable,
and the same listing marks a candidate `LeaseHeld` whenever it already carries a
claim; `internal/daemon/scheduler/selector.go` `SelectWork` drops any candidate
that is non-dispatchable or lease-held. A redispatched task is therefore never
returned by `scheduler_lease`, so `handleGateEvaluation` can record under the
same `schedulerAgentID` the scheduler stamps its own claims with and
`TaskService.RecordGateEvaluation`'s ownership guard holds without an adoption
step. Redispatch instead submits the reopened task to the **task queue**
(`internal/mcp/daemon_redispatch.go` → `LocalEnqueuer`), which the **worker**
lease path consumes — and that path does adopt the reservation
(`bridge_daemon_worker.go handleLease` → `TaskService.AdoptRedispatchClaim`)
before handing the task to an executor. The asymmetry is pinned by
`TestSchedulerLease_SelectionNeverYieldsRedispatchedTasks`.

### `scheduler_ack` / `scheduler_fail` / `scheduler_nack` / `scheduler_extend`

```
scheduler_ack    req: {"lease_token":"..."}                  res: null
scheduler_fail   req: {"lease_token":"...","reason":"..."}   res: null
scheduler_nack   req: {"lease_token":"...","reason":"..."}   res: null
scheduler_extend req: {"lease_token":"...","by":300000000000} res: {"expires_at":"...Z"}
errors (all): LEASE_NOT_FOUND, INVALID_PARAMS, INTERNAL
```

`fail` marks the task failed (local plugin: `Fail` delegates to `MarkFailed`).
`nack` is the **non-terminal** counterpart: it releases the task claim (restoring
it to claimable) and drops the volatile lease **without** `MarkFailed`, preserving
attempt accounting so the next lease token keeps incrementing. The host daemon
classifies a dispatch-start error and routes a **transient** one (executor
briefly unavailable, API overloaded/rate-limited, connection blip) to `nack` so
the task is retried on a later dispatch tick instead of being terminally lost;
only a non-transient error routes to `fail` (see `dispatchErrorIsTransient` /
`failOrNackDispatch` in `internal/daemon/daemon.go`). `ack`
drops the volatile reservation. Lease tokens are **opaque** (`lease-{taskID}-{attempt}`,
plugin-side map) — the host never parses task IDs out of them. They are volatile:
on a plugin restart the in-process lease map is lost, so `ack`/`fail`/`extend` of
a stale token return `LEASE_NOT_FOUND`; crash recovery relies on the existing
claim-timeout reclaim.

### `scheduler_scope_recompute` / `scheduler_scope_current` / `scheduler_scope_on_item_complete` (daemon.ScopeProvider)

```
scheduler_scope_recompute        req: {}                                     res: {"frontier_ids":["rel-1"]}
scheduler_scope_current          req: {}                                     res: {"frontier_ids":["rel-1"]}
scheduler_scope_on_item_complete req: {"item_key":"task-1","scope_id":"rel-1"} res: {"scope_changed":true,"frontier_ids":["rel-2"]}
```

`daemon.ScopeProvider.CurrentScope()` is a synchronous, error-free read. The host
client returns the frontier cached from the most recent `Recompute` (which does
return an error). Callers MUST call `Recompute` before relying on `CurrentScope`
— the `daemon.Run` loop does this at startup. This matches the in-process
reevaluator contract.

## HydratedWorkPayload v2

The `item.payload` JSON, schema id `weft.scheduler.hydrated_work.v2`. The shared
struct lives in `internal/daemon/scheduler_payload.go` and is imported by **both**
the plugin bridge (which marshals it) and the host hydrator (which unmarshals it),
so the contract cannot drift — the same anti-drift discipline as
`core/plugin/transport`.

```
{
  "schema": "weft.scheduler.hydrated_work.v2",
  "task_id": "task-2", "scope_id": "scope-1", "priority": "high",
  "quest": { ...internal/executor.Quest JSON... },
  "decision": {
    "mode": "queue_selection",
    "frontier_ids": ["scope-1","scope-2"],
    "selector": "scheduler.SelectWork",
    "dependency_checked": true,
    "preconditions_checked": false,
    "gates_checked": false
  }
}
```

The host decodes `quest` via `daemon.QuestPayloadHydrator` (a
neutral `executor.Hydrator`), so the host needs **no** plugin-side hydrator in the
scheduler path. (`executor.MapHydrator` cannot do this — it maps only flat
well-known keys, not a nested `quest`.)

### The `decision` block and the gated-pipeline non-goal

`decision` makes the "orchestration-decided" semantics explicit and honest. At
lease time the plugin applies: frontier membership, dependency gating, status
eligibility, priority ordering, and a successful claim — hence
`dependency_checked=true`.

It does **not** run the gated `RuntimeDispatcher` (preconditions + gates), which
is a separate execution lifecycle in `daemon.go` (the `runtimeDispatcher`
branch), not part of the queue path — hence `preconditions_checked=false` and
`gates_checked=false` in the **lease** decision block. Crossing the full gated
pipeline over the wire would conflate reservation with execution (retries, gate
output, escalation, state transitions) and far overreaches the goal of unblocking
the host scheduler driver. The gated pipeline remains host-driven (the host holds
the `Orchestrator`); **T1c** (below) makes the `Orchestrator`'s store-backed
precondition step routable over the wire so the host `Orchestrator` itself stays
domain-neutral — it does **not** move the execution lifecycle plugin-side.

## Gated-dispatch preconditions (v10.0 P4 T1c)

The daemon-mode `process.Orchestrator` (built in
`internal/cli/daemon_runtime.go::newDaemonTaskService` and passed to
`daemon.DaemonDeps.Orchestrator`) is already a domain-neutral type, but its
`RequestTransition` evaluates **preconditions** (e.g. `approved_design_if_required`,
`release_in_progress`) that read plugin SQLite stores (status-log, review-result,
release). Pre-T1c those checks were populated **in-process** via
`pluginruntime.InitRuntimePreconditions` (triggering weft-local's init-registered
initializers that close over the plugin stores) — the last domain coupling the
host scheduler composition carried besides the queue/scope/hydrator (T1b) and
gate execution (T1x `gates.evaluate`).

T1c exposes **precondition evaluation** over the wire and adds a host
`Orchestrator` seam so the precondition step routes to the plugin while edge
legality, gate-binding semantics, hints, `GateNames`, and escalation policy stay
host-side in the `Orchestrator`.

### `scheduler_evaluate_transition` (process.PreconditionRouter)

Served on the **`daemon`** component (alongside `scheduler_*`, `worker_*`,
`daemon_lock/unlock`, `retry_*`). Plugin handler:
`plugins/weft-local/pluginserver/bridge_daemon_dispatch.go`. Host neutral client:
`internal/cli/daemon_transition_plugin_backend.go::pluginTransitionBackend`,
which implements the new `process.PreconditionRouter` interface with **zero**
`plugins/weft-local` import.

It is **precondition-only**: it does NOT apply the transition, run gates, or own
state-machine edge legality (the response flags `edge_checked=false`,
`gates_checked=false` make this honest, mirroring the lease decision block).

```
req:  {
        "process_name": "sdlc",
        "from": "in_progress", "to": "completed",
        "checks": ["approved_design_if_required"],   // names bound to this from→to edge in the process YAML
        "subject": {"id": "task-2", "status": "in_progress"}   // neutral; plugin RELOADS the canonical task row
      }
res:  {
        "allow": false,
        "reason": "task task-2 entered the design path but has no approved design review; ...",
        "violations": [{"type":"precondition_failed","description":"...","severity":"high"}],
        "checked": ["approved_design_if_required"],
        "edge_checked": false, "preconditions_checked": true, "gates_checked": false
      }
errors: INVALID_PARAMS, UNKNOWN_PRECONDITION, NOT_FOUND, INTERNAL
```

- The host sends only the neutral subject (`id`/`status`/optional `kind`); the
  plugin **reloads** the authoritative task row from its own store (mirrors the
  T1b lease — the host never trusts plugin domain fields).
- The plugin runs the requested checks **in order**, stopping at the **first
  failure** (mirrors the in-process `Orchestrator`). A business denial is
  `allow=false` (NOT a protocol error); the fail-CLOSED precondition logic
  (missing store → error wrapping `model.ErrInvalid`) surfaces as a denial.
- `UNKNOWN_PRECONDITION` is a protocol error — the host process YAML referenced a
  check the plugin does not register (a config/contract mismatch, not a denial).
- DRY: the plugin handler builds its precondition set via
  `runtimeinit.NewPreconditionRegistry(store)` — the **single** definition of the
  SDLC precondition logic, shared with the in-process runtime-init path, so the
  fail-closed behavior cannot drift between in-process and over-the-wire.

### The host `Orchestrator` seam (`process.PreconditionRouter`)

`internal/process.Orchestrator` gains `SetPreconditionRouter(PreconditionRouter)`,
parallel to the existing `SetGateRouter` / `SetLocalGateRunner`. When a router is
set, `RequestTransition` collects the precondition names bound to the from→to
edge and delegates them to the router (one call); when **no** router is set it
falls back to the in-process `PreconditionRegistry` **verbatim** (pre-T1c
behavior preserved — nil-safe). `RunGate`'s known-gate guard also now accepts
**process-definition-declared** gate names (def.Gates / def.GateBindings), so a
host running an EMPTY `GateRegistry` can route gate execution out-of-process
(via `gates.evaluate`) without the in-process plugin gate initialization.

### Host neutral wiring (the T2 seam)

T2 rewires `defaultDaemonRunner` to build the daemon `process.Orchestrator` from
the neutral, discoverable process definition with **empty**
`PreconditionRegistry` / `GateRegistry`, then:

- `orch.SetPreconditionRouter(newPluginTransitionBackend(router))` — store-backed
  preconditions route over `scheduler_evaluate_transition`.
- `orch.SetLocalGateRunner(...)` over `gates.evaluate` (T1x) for deterministic
  gate execution; the existing `ProcessGateRouter` keeps review-provider gates.

This lets T2 drop `pluginruntime.InitRuntimePreconditions` /
`InitRuntimeGates` and the `services`/`storage`/`runtimeexecutor`/`weftlocal`
imports from `daemon_runtime.go` (in concert with T1b's queue/scope/hydrator
swap and T1x's gate execution), reaching **zero** `plugins/weft-local` imports.

## Host neutral driver (the T2 seam)

`internal/cli/daemon_scheduler_plugin_backend.go::pluginSchedulerBackend`
implements both `daemon.Queue` and `daemon.ScopeProvider` over `RouteDaemon`.
Every method signature references only neutral types (`daemon.*`,
`executor.Quest`) — no `plugins/weft-local` import. T2 rewires
`defaultDaemonRunner` to construct one `pluginSchedulerBackend` from the router
and pass it as both `DaemonDeps.Queue` and `DaemonDeps.ScopeProvider`, and to use
`daemon.NewQuestPayloadHydrator()` as `DaemonDeps.Hydrator` — replacing
the three in-process `plugins/weft-local` constructions.

## Other daemon providers

This scheduler and its stdio protocol, including the
`scheduler_evaluate_transition` precondition surface, are what weft-local serves
over its local SQLite queue and precondition stores. Another daemon provider that
schedules its workers some other way does not have to run this scheduler or
implement these methods; running a local-style scheduler would be a feature of that
provider, not a parity obligation.
```
