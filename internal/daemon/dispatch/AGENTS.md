# internal/daemon/dispatch — agent orientation

The host's one dispatch use case (`Service`) with `pool` and `adhoc` placement.
Plugins own task policy and persistence; this package owns no SDLC vocabulary.
Full design: [docs/architecture.md § Dispatch and placement](../../../docs/architecture.md#dispatch-and-placement),
[ADR 0020](../../../docs/adr/0020-run-identity-and-dispatch-placement.md) (run identity,
placement) and [ADR 0021](../../../docs/adr/0021-run-event-log-and-resume.md)
(event log, resume).

- **One execution path.** MCP enqueue, the daemon scheduler's frontier and
  `weft tasks dispatch --placement adhoc` all compose `Service`; the scheduler submits
  a dispatch and no longer runs a workflow in-process. Never build a second path that
  calls an executor directly. `internal/daemon/dispatch_ingress_test.go` refuses one: it
  type-checks the CLI and MCP ingress and fails on any call it has not classified.
- **Ad hoc and pool share one runner.** Engines, prompt extraction, gates and the
  finalizer come from `internal/daemon/runcomposition`, so a behaviour change in one
  placement reaches the other. Prove both with a test.
- **Ad hoc lease authority is the host's**, in the project's `daemon.db`
  (`internal/daemon/adhoclease`). Task-backed runs coordinate plugin policy through
  `internal/daemon/taskcoord` receipts before any effect.
- **A run's result is a named, retained local branch; runs never push.**
- **What a prompt must ask for, and why a taskless run cannot park**, are in
  [executor-adapters.md § Writing a prompt for a managed run](../../mcp/docs/executor-adapters.md#writing-a-prompt-for-a-managed-run).
  `--timeout` bounds the whole run. Configured attempt limits still apply.
- **Tests:** give every test a private project root (`t.TempDir()`), because `daemon.db`
  lives under it and a shared path couples unrelated test runs. This package's
  `TestMain` uses `internal/testutil/runtimeenv`; keep it, so tests never write into the
  operator's real `~/.weft/runtime`.
- **Both placements honour per-stage settings, session affinity and artifacts** when
  the provider serves the staged contract (`run_contract`). A provider that does not
  is refused only when the start state or an unavoidable stage needs them; other
  stages hit the stage-entry backstop. `--stage-range` and cross-run import stay ad hoc
  only: [stage-execution-settings.md](../../../docs/architecture/stage-execution-settings.md).
- **Refuse before effects.** A prompt-path refusal (bad range, unsupported placement)
  happens before a task is created, and a deferred pool prompt workflow-resolution error keeps its
  pinned effect order. A stored task requires a resolved workflow before
  prerequisite policy, including force (see `TestDispatchEffectOrder_*`).
- **One start-state classifier.** `ClassifyWorkflowStartStateError` owns host
  outcomes; public wire decoding stays in `core/plugin/daemonproto`. Only explicit
  provider-unavailable replies receive three read attempts with bounded backoff,
  under the unchanged preparation context. Missing task returns the public named
  error; unknown errors preserve their cause and fail closed. Retry logs exclude
  provider diagnostics and request payloads. The AST ownership guard checks both
  duplicate declarations and direct kind/type discrimination outside the owner.
- **Read retries are not lifecycle write retries.** Scheduler state entry uses
  REPORT_UNAVAILABLE / REPORT_REFUSED acknowledgment semantics. An uncertain edge
  write stops execution; it must not inherit the start-state read retry policy.
