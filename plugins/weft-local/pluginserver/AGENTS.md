# plugins/weft-local/pluginserver — the bundled plugin's stdio server

The plugin side of the daemon protocol: `bridge_daemon_*.go` serve the `worker_*`,
scheduler, lifecycle and completion-lock methods; `bridge_gate_*.go` serve catalog
gates. Full docs: [daemon-stdio-protocol.md](../../../docs/architecture/daemon-stdio-protocol.md)
for the wire surface, and [worker-lease-lifecycle.md](../../../docs/architecture/worker-lease-lifecycle.md)
for leases, the completion lock, worktree prune and the upgrade procedure.

## What bites

- **One immutable worker binding per registration**
  (`bridge_daemon_worker_binding.go`). Each request captures the published binding
  at admission and keeps it through receipt; never repoint a binding in place. A
  changed id or root is refused while leases are held (`worker_binding_held`) or
  requests are in flight (`worker_binding_busy`), and publication uses `TryLock` so
  heartbeats are never starved. `worker_binding_busy` is the shared
  `daemonproto.ErrorKindWorkerBindingBusy`, which the worker retries; an exhausted
  admission budget must answer it at every preparation step:
  [worker-lease-lifecycle.md § Registration binding](../../../docs/architecture/worker-lease-lifecycle.md#registration-binding).
- **Decode worker requests with the `daemonproto.DecodeWorker*` decoders** before
  any backend effect.
- **Lease authority has one owner per rule; reuse, never copy.** Root admission:
  `../internal/storage/lease_root.go`. Active grant and owner:
  `leaseLivenessPredicate` and `leaseAuthorityPredicate` in
  `../internal/storage/sqlite/queue_authority.go`, evaluated inside the mutating
  transaction. Generation fence: `leaseGenerationAdvance`.
- **The completion lock is bound to its acquisition.** A terminal report releases
  it in the same transaction; a dead holder's lock is reclaimed by fencing its
  generation. Never force-clear a bound record; legacy locks go through the audited
  `tasks unlock_legacy_completion_lock` after the stop-migrate-unlock-restart
  procedure.
- **Startup and periodic worktree prune share one sweep and never overlap.** The
  sweep retains anything it cannot prove disposable, rechecks eligibility inside
  the write transaction, and writes its report under the runtime root via
  `runtimepath.Current()`. Never reconstruct that path. Periodic work uses the
  registered binding and joins the stdio session's shutdown drain.
- **Gate evaluations are recorded under the published worker binding's worker id**
  (`bridge_daemon_worker_reports.go`), and `internal/service/tasks_gate_evaluation.go`
  refuses a record whose agent is not the task's claimant. That guard is the audit's
  integrity; do not relax it. A redispatched run satisfies it because the worker
  adopts the redispatch claim when it takes the completion lock
  (`AdoptRedispatchClaim` in `bridge_daemon_lock.go`), before any executor effect;
  a refused lock ends admission. A redispatch-reserved grant to an unregistered
  worker is refused and compensated with `DeclineLease`, consuming no attempt.
- **Read those records through `tasks list_gate_evaluations`** (one handler for CLI
  and MCP, `../handlers_gate_evaluations.go`), never raw SQL on `task_progress`.
- **`handleEscalate` sweeps the queue row to `failed`** even when escalation
  reporting fails, and the store commits the pause and queue terminalization
  atomically (`../internal/storage/sqlite/queue_terminal.go`). Queue `failed` does
  not distinguish escalation from execution failure. A row left non-terminal after
  its task left the work states is terminalized by the lease-time reaper
  (`queue_reap.go`) before it can be leased; a blocked task's row stays pending but
  is skipped. Queue inspection reports stored facts without repairing them.
- **Served gates are the catalog gates** named by `../internal/gatecatalog`
  (adapters in `bridge_gate_adapters.go`, `bridge_gate_registry.go`); the
  underscore review aggregates are built in `../gateprovider`. Names match bindings
  exactly; `TestWorkflowGateBindingsResolve` in `../internal/runtimeinit` pins every
  shipped binding. Catalog and evidence contracts: `../internal/gates/AGENTS.md`.
- **`self_hosting_docs_test.go` derives its fixture from the doc-generator
  registry**: it copies every `.weft/doc-generators.yaml` target plus
  `go list -deps -json` of each generator command into a temp project, and builds
  its own host rather than trusting the repo-root `./weft`. A registry command that
  is not `go run ./<pkg>` fails loudly. Never hand-type the source list.
- **Artifact hooks are served in `bridge_artifact_hooks.go`.** The hook stores and
  reviews under the executing author it is given, never a fallback claimant, and must
  acknowledge every control effect explicitly (store, review, lifecycle move): a logged
  failure is not an acknowledgement. Contract:
  [stage-artifact-hooks.md](../../../docs/architecture/stage-artifact-hooks.md).
