# internal/mcp — MCP server, error rendering, served docs

Tool dispatch, error rendering, the host-embedded doc registry, and the `daemon`
tool. Read this before touching doc serving, error envelopes, the daemon tool, or
anything that depends on "what weft is currently running".

Full docs:
- [host-binary-staleness.md](../../docs/architecture/host-binary-staleness.md) —
  the converged install, the freshness verdicts, the response envelope.
- [served-doc-surfaces.md](../../docs/architecture/served-doc-surfaces.md) — topic
  resolution, provenance, live topic sets and the plugin-inventory snapshot.
- [daemon-owner-bindings.md](../../docs/architecture/daemon-owner-bindings.md) —
  which owner serves escalations, workers and queue admin; the restart latch.
- [protocol-error-details-typing.md](../../docs/architecture/protocol-error-details-typing.md)
  — `Details` typing and MCP error rendering.
- [ADR 0009](../../docs/adr/0009-active-project-workflow-dispatch.md) — enqueue and
  redispatch resolve the active project workflow.

## What bites

- ⛔ **The MCP server and the CLI can be different builds.** `make build` alone
  leaves `$(INSTALL_DIR)/weft` behind, and a running daemon never picks up a new
  binary: the client must exit and relaunch (`/mcp reconnect` does not respawn it;
  SIGHUP kills it). Attribute a result to the binary (`weft --version`), never the
  checkout.
- ⛔ **`stale_binary.go` refuses both failure states** (`stale`, `unverifiable`), and
  every state and reason code is declared once in `internal/freshness`. Disagreeing
  provenance is `unverifiable`, never a silent winner; a malformed stamp is never
  read as absent. Keep that shape; do not soften it into a warning.
- ⛔ **Every tool response carries `daemon_freshness` as a second content block.**
  Do not read only block `[0]`, and never compare response hashes across processes.
- **Doc bodies and topic sets refresh live; the plugin set is a boot snapshot.** A
  newly installed plugin needs a restart. Host-embedded topics
  (`internal/mcp/docs/*.md`) have no on-disk source: only a rebuild changes them.
- **Bare and `owner:topic` lookups share one resolution helper**; a fix to one path
  only ships half a fix.
- **Never hand-edit inside a generated region** of an embedded topic; `make generate`
  syncs it. Verification derives its target from `.weft/doc-generators.yaml`;
  whole-file outputs have separate producer registrations in the Makefile.
- **Daemon dependencies come from the daemon owner**, wired by
  `internal/app.ResolveDaemonBindings`. Surface a restart latch
  (`plugin.IsDaemonRestartRequired`) as itself: never serve a cache or partial rows
  past it.
- **A new call in `daemon action=enqueue` must be classified** in
  `dispatchIngressCalls` (`internal/daemon/dispatch_ingress_test.go`), with a comment
  saying why it has no effect; effects go through `dispatch.Service`.
- **Enqueue and redispatch select the workflow through one selector**
  (`selectTaskWorkflow`). Both placements refuse a fresh stored-task dispatch without a workflow before invoking prerequisite policy.
