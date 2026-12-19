# internal/plugin — discovery, precedence, ownership, routing

Discovers plugins from every source, resolves precedence and component ownership,
and routes component requests to the owner. It is **core-neutral**:
`make lint-core-purity` scans it; no SDLC vocabulary, no `plugins/weft-local` imports.

Full docs:
- [bundled-plugins.md](../../docs/architecture/bundled-plugins.md) — discovery
  dedup, ownership rank, capability resolution, the bundled materializer and its
  cache, test hermeticity.
- [boot-and-store-safety.md](../../docs/architecture/boot-and-store-safety.md) —
  which discovered plugins are started.
- [daemon-owner-bindings.md](../../docs/architecture/daemon-owner-bindings.md) —
  the pinned daemon router and the restart latch.
- [daemon-stdio-protocol.md](../../docs/architecture/daemon-stdio-protocol.md) —
  the `daemon` component protocol, worker plugin loading, and the handshake gotchas.
- [ADR 0008](../../docs/adr/0008-review-owner-ranks-by-declared-gate-types.md) —
  how the `review` owner is chosen.

## What bites

- **Precedence lives in `pluginSourceRank`** (bundled ranks lowest for component
  ownership). Never special-case a source with an ad-hoc comparison, and never
  promote the bundled plugin over another source.
- **`ComponentRouter.ComponentForCapability` resolves by source precedence**, not map
  iteration order: `project > installed/user > embedded > bundled`, with equal ranks
  tie-breaking by ascending plugin id then component name through
  `capability.Precedes` — the same ordering the capability registry applies, so the two
  surfaces cannot disagree ([internal/capability](../capability/AGENTS.md)). It still
  selects only an active component the plugin authoritatively owns.
- **Ownership ≠ routability.** `findProvider` refuses an owner that is not
  `StateActive`; a loaded but never-activated plugin serves nothing. Callers must
  `Reconcile`, not `Activate` by hand.
- **Routing rollback does not erase tool precedence.** `OwnershipAdmissionSnapshot`
  retains failed preferred declarations as rejection evidence only, never routing
  authority: [activation-failure precedence](../../docs/architecture/bundled-plugins.md#2-component-ownership-rank-pluginsourcerank--reconcile).
- **A pinned daemon router treats an inactive binding as no provider**, and a
  binding change latches `*DaemonBindingsChangedError`. Classify it only with
  `IsDaemonRestartRequired` (`daemon_restart.go`); never mask it with a cache or a
  partial result.
- **Discovery ≠ activation.** The host starts only plugins that OWN a component
  after `Reconcile`, not those that merely declare one. Never activate a
  zero-component plugin.
- **One `gates.evaluate` client** (`gates_evaluate.go`), shared by `weft gate run`
  and the worker adapter. Do not add a second.
- **Ambient inheritance and host injection are separate.** Keep USER and LOGNAME
  out of the allowlist. Only `consumes_login_name` enables their injection.
  Undeclared plugins inherit ambient login names in observe mode only.
- **Tests that materialize bundles isolate the cache** with
  `t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())`; verify on a clean clone.
- **Handshake EOF normalization is narrow on purpose**; do not broaden
  `isEOFLikeReadError`.
- **`TestLifecycle_*` spawn real subprocesses**; this package runs serialized in
  `make test`. Reproduce a failure in isolation, not under a busy `go test ./...`.
- The stdio framing is `core/plugin/transport/`; never reimplement it here.
