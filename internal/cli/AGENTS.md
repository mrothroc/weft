# internal/cli — host CLI and the neutral daemon driver

The host command surface. Its production code imports no plugin package:
`make lint-core-purity` scans it, its allowlist
(`tools/lint-core-purity/testdata/allowlist-internal-cli.txt`) is empty, and the
exit gate forbids adding a `KEEP-PERMANENT-COMPOSITION` entry. Reach the plugin
through `pluginproxy` and the daemon protocol.

Full docs:
- [daemon-stdio-protocol.md](../../docs/architecture/daemon-stdio-protocol.md) — the
  protocol backends here, worker plugin loading and gate routing.
- [worker-lease-lifecycle.md](../../docs/architecture/worker-lease-lifecycle.md) —
  worker capacity, workspace selection and the runtime root this package resolves.
- [cli-help-composition.md](../../docs/architecture/cli-help-composition.md) —
  proxy-generated entity commands, and why `--help` is not an inventory.
- [gate-authoring-surfaces.md](../../docs/architecture/gate-authoring-surfaces.md)
  — `weft gate run` and its exit contract.

## What bites

- **`daemon_worker.go`, `daemon_scheduler.go` and `daemon_runtime.go` import no
  `plugins/weft-local` code.** They drive the plugin over stdio through the
  `daemon_*_plugin_backend.go` files.
- ⛔ **`loadWorkerPlugins` must call `pluginMgr.Reconcile`** and discover with
  `plugin.DiscoverEnabled`. A manual `Activate` once left the worker with no review
  provider and a gate runner that passed everything
  (`TestLoadWorkerPluginsReconcilesOwners` pins it).
- ⛔ **The worker backend follows the daemon owner's declared trust, never a
  credential.** A set `WEFT_WORKER_CREDENTIAL` means remote-worker intent: a local
  owner with it set is refused with the remedy, and an untrusted remote-operator
  declarer is refused. Resolve owners through `daemon_binding_wiring.go`, and treat a
  `plugin.IsDaemonRestartRequired` error as a restart, never a fallback:
  [daemon-owner-bindings.md](../../docs/architecture/daemon-owner-bindings.md).
- **Worker capacity and workspace selection have one authority each**
  (`daemon_worker_capacity.go`, `daemon_worker_workspace.go`). A
  persistent worker in `shared`/`worktree` mode requires a per-lease provisioner,
  a contained runtime location and a resolvable HEAD. Dedicated selects the
  existing project-root provider under configured `max_concurrent == 1`.
  Runtime paths come only from `internal/worker/runtimepath`.
- ⛔ **`--help` is not an inventory of what a command accepts.** Use
  `weft __complete <tool> <action> --`. Help lists the core `quest` command inside
  an initialized project (the selected root has a `.weft` directory).
  `TestCLIMCPParameterParity` guards the class.
- **Never hand-copy a limit into a schema description**; help renders schema
  bounds generically.
- **`weft gate run` imports no plugin code** and passes only on an explicit
  provider `passed`; its exit contract is pinned in `test/e2e/runtime/gate_test.go`.
  Do not hand-copy evidence help text into tests.
- **A new call on the dispatch path must be classified.** The functions behind
  `weft tasks dispatch` are listed in `dispatchIngressCalls` in
  `internal/daemon/dispatch_ingress_test.go`, which fails on any call it has not
  classified. Add the call there with a comment saying why it has no effect, or route
  the effect through `dispatch.Service`.
- **`weft workflow show` and dispatch share one loader**
  (`core/process.LoadProjectWorkflowFile`) and one tier-1 body check
  (`core/process.RejectUnsupportedProjectGateBodies`), and `workflow show` validates
  against `internal/plugin.StaticGateInventory` (ADR 0009). See
  [architecture.md § Which definition a dispatch actually runs](../../docs/architecture.md#which-definition-a-dispatch-actually-runs).

- **Capture is an acknowledged collector protocol.** Register secrets before
  exposing a producer, keep captured descriptors blocking, and sanitize raw slog
  values before formatting. Explicit shutdown starts ordinary drainage without
  cancelling crash finalization; observed-crash and post-exit deadlines are separate.
  Loss receipts replace raw crash fallbacks. `worker logs` requires identity-bound
  generation evidence; `--allow-legacy` warns before output and never rewrites files.
  See [capture contracts](../../docs/architecture/e2e-harness.md#headless-capture-and-startup-contracts).

## Test gotcha

**A test never writes into the checked-out tree.** A probe test that wrote a `.go`
file into this package raced a parallel scanner of the real tree and failed
`make check`; copy what you need into `t.TempDir()` and probe the copy.

**Both dispatch placements pin the local-commit prompt line.**
`TestAdhocPromptIncludesLocalCommitRule` covers ad hoc, and
`TestPoolNoWorkflowPromptIncludesLocalCommitRule` dispatches a no-workflow pool
lease through the shared worker engine factory so an ad hoc-only injection
cannot pass. Keep both assertions against the literal rule and preamble.

**This package uses `GO_TEST_TIMEOUT` (10m by default).** Use the `default` key
from `make print-test-timeouts` to see its configured limit. Put enrollment tests
in `internal/cli/enrolltest`, workspace recovery tests in
`internal/cli/recoverytest` and foreground dispatch workflow and land ingress
tests in `internal/cli/foregroundtest`. Keep foreground fixtures serial within
their package because they replace the invoker and mutate Cobra and environment
state. Keep the CLI re-exec entry and direct private-state checks here. Put other
new tests that spawn `weft` subprocesses in `internal/cli/processtest`. Use
`internal/testutil/cliartifact` for the shared CLI driver.
When the timeout fires, the test it names was only the one still running:
[e2e-harness.md § Known intermittent tests](../../docs/architecture/e2e-harness.md#known-intermittent-tests).

Daemon and app tests boot the real plugin subprocess from the **gitignored staged
binary**: run `make build` first (or rely on `make test`'s `stage-bundled-binary`
dependency). `test/e2e` worker timeouts are deliberately generous; see
[e2e-harness.md § Worker timeouts](../../docs/architecture/e2e-harness.md#worker-timeouts).
