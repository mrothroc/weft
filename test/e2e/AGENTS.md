# test/e2e — real subprocesses, real stores, one binary

Full docs: **[e2e-harness.md](../../docs/architecture/e2e-harness.md)** (layout,
binary selection, isolation, observation traps, intermittent tests) and
**[e2e-capstones.md](../../docs/architecture/e2e-capstones.md)** (what capstones
prove). This file is only what bites.

- **The local worker runs the STAGED weft-local plugin, not your source.** A
  mutation proof on a worker path rebuilds (`make build`) after mutating and after
  restoring; otherwise the mutation never executes. Detail:
  [e2e-harness.md](../../docs/architecture/e2e-harness.md).
- **A mutant must fail on its intended assertion.** A red in teardown (for example a
  sandboxed runner that denies the process census its `ps`) proves nothing, and a
  mechanism with a redundant sibling (the wait-delay backstop) cannot be isolated
  end to end:
  [mutation-proof-method.md § Ways a green lies](../../docs/architecture/mutation-proof-method.md#ways-a-green-lies).
- **`WEFT_RUNTIME_DIR` must be mode 0700**, outside `~/.weft`; otherwise MCP tests
  fail with a bare "read response: EOF".
- **Execute only a binary the test built or verified**, never the repo-root
  `./weft`. Run under the pinned toolchain; an ambient newer Go makes capstones
  refuse with `binary_toolchain_mismatch`.
- **Isolate every weft-local invocation in a temp project with its own `.weft/`**,
  and open stores a live subprocess may hold only through `e2eutil.OpenCapstoneDB`.
- **Never `UPDATE task_queue` / `INSERT` to inject state.** Dispatch through the
  real CLI or MCP path.
- **A fake codex must emit the native `--json` event stream**; start from
  `e2eutil.WriteFakeCodex`, and have a capstone oracle name the terminal cause it
  expects: [e2e-harness.md § Isolation](../../docs/architecture/e2e-harness.md#isolation).
- **Assert at the boundary** (rows, exit codes, envelopes). Read gate evaluations
  through `tasks list_gate_evaluations`, not SQL.
- **A log assertion needs a log that can show the line.** `--silent` workers log
  only ERROR unless `WEFT_LOG_LEVEL=INFO`; plugin log lines arrive at host DEBUG.
  Pair every absence check with a same-run positive control.
- **The positive control is part of the deliverable**; attribute it by
  `weft --version` and linker stamps, never `vcs.revision`.
- **Never fire the real desktop notifier**; keep the shims installed before MCP or
  workers start.
- ⛔ **`capstones/ae_capstone_test.go` pins the gate inventory as a hand-written
  constant.** Adding a gate breaks it with no warning. Update the constant; never
  delete the pin or loosen the assertion.
- ⚠️ **Known intermittent tests are listed, with their symptoms, in**
  [e2e-harness.md § Known intermittent tests](../../docs/architecture/e2e-harness.md#known-intermittent-tests).
  The historical MCP producer exit with `send on closed channel` came from
  task-event socket shutdown closing the event channel before connection handlers
  finished. Shutdown now closes active connections to unblock reads, joins handlers
  before closing the event channel, and retains nonblocking delivery for stopped
  consumers; treat a recurrence as a regression.
  Match the symptom and cite it; rerun or measure a rate only as
  [maintainer-guide.md § Proportionate verification](../../docs/maintainer-guide.md#proportionate-verification)
  allows, and never raise a deadline or add a sleep. **`TestDogfoodCanary_FirstSessionMode1MCP`
  sets its own runtime directory**, running one arm with `WEFT_RUNTIME_DIR` set
  and one without; it does not read the caller's value.
- **Capture each package's exit code on its own line** when running packages
  yourself; a pipe hides the status.

## Package execution

The gate discovers tests through Go's package selection. Keep the serial
`-count=1 -p=1 -parallel=1` flags for the serial runner. Its package limit is
`SERIAL_TEST_TIMEOUT` (15m by default). The canary uses `CANARY_GO_TEST_TIMEOUT`
(60s by default).
Native Go package results report elapsed time and failures.
