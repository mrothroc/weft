# internal/worker — host worker runtime state and credentials

Two kinds of state live here, and they must never mix: **non-secret runtime state**
(`runtimepath`, `runtimeregistry`, `logsink`, `logtail`, `roster`) and **worker
credentials** (`credential*.go`). Full docs:
[daemon-config.md § Worker runtime pools](../../docs/architecture/daemon-config.md#worker-runtime-pools)
and [worker-lease-lifecycle.md § Runtime root](../../docs/architecture/worker-lease-lifecycle.md#8-runtime-root).

## What bites

- **Tests use the shared worker environment.** `runtimeenv.Run` disables the OS
  worker keychain and supplies a random package scope. Harnesses that already own
  HOME use `runtimeenv.RunWorker`. Pass deliberately assembled child environments
  through `runtimeenv.WorkerEnv` so related invocations share the same scope.
  Fixture keychain operations use an injected backend.
- **Test hosts come from the tagged build owners.** Use `e2ehost` or
  `cliartifact` to build and verify `weft_test_host` artifacts. The tag excludes
  the native adapter and enables test identities even in a child without a
  scope variable. The shared source guard rejects unowned host build routes.
  [E2E build and environment contract](../../docs/architecture/e2e-harness.md#the-binary-a-test-runs)
- **`runtimepath` is the only place a runtime path is derived.** Registry, logs,
  managed workspaces, prune reports and the bundled-plugin cache all come from its
  `Layout` accessors. A guard test (`runtimepath/guard_scan_test.go`) fails on a
  second derivation of the runtime directory anywhere else.
- **`runtimepath` is also the only reader of the runtime-root environment.**
  `runtimepath/environment_reader_guard_test.go` rejects a direct read elsewhere.
  Its list of older readers is a shrink-only ratchet: remove an entry when you move
  that consumer to the owner; never add one.
- **Owner evidence is one deadline per probe, not one shared budget.**
  `captureOwnerEvidence` bounds `procidentity.Capture`, each
  `ExecutionProbe.Capture` topology read and the optional parent capture
  separately (`ownerProbeBudget`) so a single stalled probe cannot consume the
  budget the mandatory creator checks need; a mandatory timeout is fail-closed
  and names the probe, while a slow optional parent capture degrades to
  pid-only evidence. The whole capture keeps `ownerCaptureBudget` as a backstop.
- **Private directories go through `runtimepath.EnsurePrivateDirectory`.** It
  resolves the existing ancestor first, so a `HOME` behind an absolute symlink
  works; a hand-rolled `MkdirAll` plus permission check gets that wrong.
- **`WEFT_RUNTIME_DIR` relocates runtime state, never credentials.** Credential
  files and the project-root pin under `$HOME/.weft/workers` stay where they are.
  The registry and log sink write only under the runtime root's `workers`
  directory, never the credential directory; their closed record types carry no
  credential field.
- **An explicit runtime root fails closed**: exactly 0700, owned by the invoking
  user, a real directory, no symlinked children, and outside the source checkout
  and its Git common directory. Readers never create it; only `EnsureRoot` writers
  do.
- **Detached output uses the separate collector's shared streaming sanitizer and
  `Sink.WriteCaptured`.** No producer owns a raw log or crash file. Separable
  streams use exact streaming matching. Shared unframed descriptors mask
  contiguous credential fragments at the admission floor.
  Capture-owned per-file generation evidence is required by readers; legacy access
  is explicit and warned. See the [capture and migration contracts](../../docs/architecture/daemon-config.md#worker-log-migration).
