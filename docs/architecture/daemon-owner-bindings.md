# Daemon owner bindings: who serves each daemon dependency

Every daemon-facing dependency the host wires (escalation access, worker inventory,
queue administration, enqueue placement, task watch, the completion locker, the
worker backend) is selected from **the capability owner's declared trust**. It is
never selected from the presence of a credential, from `storage:cloud`, or from a
plugin's name. Once selected, the bindings are pinned for the life of the process;
a change of owner, trust or transport latches a restart-required error that every
consumer surfaces instead of serving the previous owner's data.

This is the owner-based wiring half of the boundary contracts. The wire protocol
these bindings route over is [daemon-stdio-protocol.md](daemon-stdio-protocol.md);
the worker's own registration binding inside the bundled plugin is
[worker-lease-lifecycle.md § Registration binding](worker-lease-lifecycle.md#registration-binding).

## Source map

| Concern | Owner |
|---|---|
| Composition of the daemon tool dependencies | `ResolveDaemonBindings` in [`internal/app/daemon_bindings.go`](../../internal/app/daemon_bindings.go) |
| Owner mode from declarations and trust; the one remote-operator predicate | `ResolveDaemonOwner`, `RemoteDaemonOperatorDeclared` in [`internal/app/daemon_routing.go`](../../internal/app/daemon_routing.go) |
| Trusted source rule for a remote operator | `TrustedDaemonOperatorSource` in [`internal/app/daemon_worker_mode.go`](../../internal/app/daemon_worker_mode.go) |
| Fail-closed escalation and lifecycle guards | [`internal/app/daemon_binding_guards.go`](../../internal/app/daemon_binding_guards.go) |
| Pinned router, one scope per manager, binding listener | [`internal/plugin/component_binding.go`](../../internal/plugin/component_binding.go) |
| Restart latch error and its one predicate | `DaemonBindingsChangedError`, `IsDaemonRestartRequired` in [`internal/plugin/daemon_restart.go`](../../internal/plugin/daemon_restart.go) |
| CLI call-site adapters (worker, task watch) | [`internal/cli/daemon_binding_wiring.go`](../../internal/cli/daemon_binding_wiring.go) |
| Worker backend selection and the credential rule | `loadWorkerPlugins`, `buildWorkerBackend` in [`internal/cli/daemon_worker.go`](../../internal/cli/daemon_worker.go) |
| Auth defaults from enabled plugins only | `Load` in [`internal/authconfig/auth_runtime_config.go`](../../internal/authconfig/auth_runtime_config.go) |

Characterization of the pre-change behaviour, and the assertions this design
inverted, are the `TestDaemonDependencyResolutionCharacterization_*` tests in
`internal/app`, `internal/mcp`, `internal/cli` and `internal/authconfig`.

## Selection follows the owner's declarations

`ResolveDaemonOwner` reads only the selected `daemon` binding. Its result,
`DaemonOwnerMode`, records what that owner declares and at which trust:
`daemon:worker-lifecycle` at `local` or `cloud` trust, `daemon:worker-fleet` at
`cloud` trust, and `daemon:worker-operator` at `cloud` trust from a trusted
source. An owner that declares both a local and a remote worker backend is refused
as conflicting. Every consumer derives its decision from that one mode:

- **Escalation access.** The canonical read is MCP `worker action=escalations`
  or CLI `weft worker escalations`. A local-lifecycle owner gets the lazy reader
  of `<projectRoot>/.weft/daemon.db`, opened only after the writer creates it.
  For a non-local owner the read uses the pinned daemon transport, negotiates
  the lifecycle and settlement contracts, and requests pending rows for the
  project root. An unavailable remote contract is a refusal. The host never
  falls back to the local inbox for that binding.
- **Worker inventory and queue administration** come from a remote-fleet owner,
  assigned explicitly. There is no override field: the old
  `DaemonToolDeps.WorkerQuerier`, which silently replaced the lister and the queue
  admin, is gone. The `WorkerQuerier` interface remains only as the combined shape
  `mcp.ProtocolWorkerQuerier` implements. A cancel or requeue with no queue
  administration names the selected owner (`none configured` when there is none),
  not a product.
- **Remote daemon surfaces** (status, models, metrics, patches, events, enqueue
  placement) and the task-watch permission follow the owner's fleet and lifecycle
  declarations, not `storage:cloud`. Storage and daemon ownership are independent.
- **The completion locker** is omitted only for a trusted remote operator, which
  locks server-side. An untrusted or local declaration of the same capability name
  does not select the remote path.

**Why.** Before this, credential presence and storage mode chose the backends. A
local daemon owner with remote-provider credentials in the environment lost its local
escalation reader; a disabled plugin still contributed auth defaults; an override
field could replace the worker lister with a different owner's. Each of those
answered for an owner the operator had not selected. Credentials now configure the
selected provider's auth; they never select ownership.

## One-shot reconciliation

`App.Reconcile` requires the pinned daemon owner to also own storage.
For [explicit apply](../adr/0029-owner-declared-reconciliation-actions.md)
the owner must declare `daemon:reconcile-v1`, `daemon:reconcile-runtime-v1`
and `daemon:reconcile-actions-v1`. The host accepts actions at `local` trust
(including weft-local) or `cloud` trust from an authenticated cloud owner.
The owner authorizes the caller and checks the signed condition at claim.
Neither `LocalLifecycle` nor `RemoteEnqueue` gates `--apply`. The host
dispatches synchronously through ad hoc placement on the calling machine
and never submits these actions to the owner's queue.

## Pinned bindings and the restart latch

`ResolveDaemonRouting` pins the daemon owners once per plugin manager
(`PluginManager.ResolveDaemonRouter`), so the app and CLI share one scope even when
they enter through different catalog routers. Other components (auth, gates,
storage) keep their own routing.

A pinned router treats an **inactive or absent binding as no provider**:
`findProvider` returns nil, `HasComponentProvider` is false, and a route refuses
with the same "no active plugin provides component" error as an unowned component.
A pinned router with no validator fails closed. Unpinned routers keep their
permissive behaviour.

A relevant owner, declaration, trust or transport change on refresh latches
`*plugin.DaemonBindingsChangedError`, naming the surface and the old and new
owners. A no-op reconcile and an unrelated plugin refresh do not latch. Exactly one
ownership listener is live per daemon router (`WatchBindingChanges` swaps the
retained listener), and closing daemon routing detaches it and clears the cached
router, so a later resolve builds a fresh scope rather than reusing a
decommissioned one.

**Every consumer classifies the latch with `plugin.IsDaemonRestartRequired`**,
wrapped or not, and surfaces it. The worker lane cache and the omega map drop their
cached value and stop refreshing; the lane snapshot carries the latch as
`binding_error`. Worker liveness and redispatch return the latch itself (a tool
error carrying the restart remedy), not a generic "unavailable". The composite
worker lister refuses the whole listing if any member is latched, in strict and
non-strict mode, and an earlier transient error never masks a later latch.
Ordinary transient errors keep their last-good or partial-result behaviour.

**Why.** Serving a stale cache after an owner change means answering with the
previous owner's workers, escalations or queue. The latch is the only signal an
operator gets that a restart is needed, so masking it with partial rows or a
generic unavailability defeats it. The latch type lives in `internal/plugin`
because `app`, `mcp` and `cli` all classify it, and `app` imports `mcp`.

## Worker backend and the credential rule

`loadWorkerPlugins` always runs `Reconcile`, so the daemon owner is resolved
before any backend is chosen. Credential environment stays blocked for every
plugin except the selected trusted provider, and is applied before any plugin
starts. `buildWorkerBackend` then selects:

1. **A trusted remote operator** (or remote-worker intent) uses the credential
   backend over the daemon protocol, with the pre-selected per-worker credential.
2. **A set `WEFT_WORKER_CREDENTIAL` means remote-worker intent.** With a local
   daemon owner it is refused with an error naming the owner and both remedies:
   unset the variable to run a local worker, or activate a trusted remote worker
   provider.
3. **An owner that declares the remote operator capability but fails the trust
   gate** is refused with the fail-closed text; it is never served as a plain
   plugin worker.
4. **Any other daemon owner** gets the plain plugin backend. No owner at all is a
   configuration error: the host owns no task queue, so there is no in-process
   fallback.

The trust gate (`TrustedDaemonOperatorSource`) admits only a non-project source
over stdio whose directory is outside the project's `.weft/plugins`, compared by
physical path so a symlink cannot evade it. The credential lifecycle itself is
[worker-credential-auth-boundary.md](worker-credential-auth-boundary.md).

**Why.** Previously a local owner with the credential set skipped `Reconcile` and
reported a misleading "component daemon owner ... unavailable", and an untrusted
declarer could be served as a plain worker. Intent that cannot be honoured is
refused with the remedy, not reinterpreted.

## Auth defaults from enabled plugins only

`authconfig.Load` discovers with `plugin.DiscoverEnabled`, so a plugin disabled via
`plugins_disabled` contributes no auth defaults, and `weft auth login` names the
disabled plugin to enable. The precedence rules themselves are in
[`internal/authconfig/AGENTS.md`](../../internal/authconfig/AGENTS.md).
