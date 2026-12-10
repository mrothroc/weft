# internal/app — composition root and boot sequence

Wires the host runtime: discovers and loads plugins, boots the stdio ones, checks
storage readiness, resolves the daemon dependencies, and constructs the `App` the
CLI and MCP server drive. It imports no plugin package: the bundled plugin is
reached over stdio like any other, and `make lint-core-purity` fails any production
plugin import here.

Full docs:
- [boot-and-store-safety.md](../../docs/architecture/boot-and-store-safety.md) —
  boot activation, the readiness probe, startup causes and teardown.
- [daemon-owner-bindings.md](../../docs/architecture/daemon-owner-bindings.md) —
  `ResolveDaemonBindings`, owner modes and the restart latch.
- [explicit-store-selection.md](../../docs/architecture/explicit-store-selection.md)
  — `--db` / `WEFT_DB` refusal for providers that do not consume a local store.
- [environment-and-transport.md](../../docs/plugins/environment-and-transport.md) —
  env contract, handshake, host-mediated login.

## What bites

- **Boot starts only plugins that own a component after `Reconcile`**
  (`componentsOwnedBy` in `app_plugins.go`). Never reintroduce a fallback that
  activates a zero-component plugin: its placeholder binary is often the host
  `weft`, whose stdout breaks the handshake on every command.
- **A failed preferred declarer blocks lower-ranked same-name tools**, even after
  routing ownership rolls back and even with a retained transport handle. Keep
  preferred-declaration rejections separate from callable owners:
  [activation-failure precedence](../../docs/architecture/bundled-plugins.md#2-component-ownership-rank-pluginsourcerank--reconcile).
- **The storage readiness probe is entity-neutral** (`StorageMethodPing`), runs only
  when the caller passes `requireStorageReady` (quest-only runs do not), only for
  stdio providers, and degrades to boot-proceeds when unsupported.
- **Daemon dependencies come from the daemon owner's declared trust**, never from
  credentials or `storage:cloud`. Add a dependency in `ResolveDaemonBindings`, and
  surface `plugin.IsDaemonRestartRequired` errors; never cache past them.
- **What weft-local retains depends on the installed higher-precedence plugin's
  manifest**, which lives outside this repo. `TestBootStdioPlugins_RetainedComponentSet`
  reads the real manifest; re-verify rather than assume.
- **Do not add a `Close()` on an early boot-failure return**; deferred teardown
  already runs it.
- **Tests spawn real plugin subprocesses** and run serialized (`-p 1 -parallel 1`).
  Re-run a failure in isolation before calling it a regression.
