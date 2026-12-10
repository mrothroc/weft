# ADR 0015 — The plugin owns the status-to-state mapping

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted (2026-09-23); operator-ratified 2026-10-01
- **Task:** an internal task
- **Release:** an internal release ("Checks That Don't Check — AQ: the plugin owns the status→state mapping")
- **Scope:** Design only. No code change accompanies this record.
- **Implemented by** (release AQ, in dependency order, each blocked on this record):
  - an internal task — protocol: define and version the daemon call, with a pinned wire contract
  - an internal task — plugin side: weft-local answers from its own status vocabulary
  - an internal task — cutover: the host asks instead of inferring; the inference path is proven dead
  - an internal task — fail-closed: refuse a dispatch whose status has no meaningful start state
  - an internal task — guard: a permanent test using a process whose state names do not resemble SDLC statuses

The stored-task absence and force behavior in this record was amended by
[ADR 0020 §6](0020-run-identity-and-dispatch-placement.md#6-keep-a-documented-no-workflow-branch-inside-the-seam).

## Context and ownership

Task status and process state are different namespaces. Statuses are plugin
vocabulary, generated from the lifecycle YAML the active plugin embeds
(`plugins/weft-local/internal/model/task_lifecycle_generated.go`, source
`sdlc-contract/workflows/software-engineering.yaml`). Process states are
whatever the resolved workflow file declares. They coincide for
`software-engineering` only because that file named its states after statuses.
A custom workflow does not: `examples/weft-example/workflows/example.yaml`
declares `queued`, `processing`, `done`, `failed`, `cancelled`, none of which
is a task status.

The host is domain-neutral. `docs/plugin-equivalence.md` and the Platform
Identity section of `docs/architecture.md` put SDLC vocabulary in plugins;
`make lint-core-purity` rejects it in host paths. The host already treats
status as an opaque string: `DispatchTask.Status`
(`internal/mcp/dispatch_lifecycle.go`) and `DispatchTaskWire.Status`
(`internal/daemon/dispatch_payload.go`) carry it without interpretation, and
`EscalatedState()` is asked of the plugin rather than hardcoded.

Two host sites still infer a start state from that opaque string.

**Enqueue.** `internal/mcp/daemon_enqueue.go` copies `task.Status` into
`taskStatusForWorkflow` and passes it to `resolveWorkflowSpec`.
`internal/mcp/daemon_enqueue_helpers.go` (`resolveWorkflowSpec`) treats a
non-empty start state as a hint: if it names a state in the resolved
definition, start there; otherwise fall back to `def.Initial` and return no
error. [ADR 0014](0014-task-status-is-a-hint-at-enqueue.md) accepted that
behavior and deferred the proper fix to this task. ADR 0014's deferred-fix
sentence named an internal release. That id was stale. The live
release for this task is an internal release. ADR 0015 amends ADR 0014 in
place: the status line names this record, and the deferred-fix sentence
cites the live release. The worker fail-closed line of ADR 0014 stands.
This is an amendment of the deferred ownership, not a wholesale supersession
of the accepted decision.

**Redispatch.** `internal/mcp/daemon_redispatch.go` `buildRedispatchWorkflowSpec`
calls `resolveWorkflowSpec(processName, "")` and then overrides `StartState`
unconditionally: `workflow_state` from the escalation metadata, else
`task.Status`, else leave the initial. The override does not consult
`def.States`. A status that names no state is written onto the lease anyway.
The brief's line range (195–201) matches the source.

The worker then fails closed. `core/worker/workflow.go` `RunWorkflow` takes
`lease.Workflow.StartState`, substitutes `def.Initial` only when it is empty,
runs `normalizeWorkflowStateAlias`, and `refuseUnknownWorkflowState` refuses
an unknown state (`state %q is not a state in process %q; refusing to run`).
So the two inference sites do not agree with each other. Enqueue swallows a
mismatch. Redispatch manufactures an explicit start state the worker will
refuse.

`normalizeWorkflowStateAlias` is a third inference, and it is host-owned
vocabulary: it rewrites `waiting_for_human` to `escalated` and the reverse
when only one of those names exists in the definition. That is a
status-to-state mapping living in `core/worker`. It is the mapping this task
exists to move.

The resumed-run contract is already documented and is not this task.
`docs/architecture/daemon-stdio-protocol.md` records that redispatch re-enters
at the escalation state (`escalated`), whose only outgoing edge is
`in_progress`, so the resumed attempt re-runs the gates that rejected it. The
mapping this ADR moves is how a status becomes a start state. It does not
change which state a resume is supposed to re-enter.

No KB decision covers this task. A search for the task id returned no matches
among 656 searchable decisions; a positive-control search returned matches, so
the zero is the corpus and not a failed query.

## Decision

### The plugin owns the mapping; the host asks

The active daemon-component owner is the only place that both knows its own
status set and resolves the workflow for the task. The host stops inferring.
At both enqueue and redispatch, the host sends the opaque status (and, for
redispatch, the escalation's `workflow_state` when one is recorded) and takes
back a start state it does not interpret.

The ask is a new daemon method, declared once in `internal/daemon/daemonproto`,
pinned in `daemonproto/wire_pin_test.go`, and registered on the MCP
daemon-dispatch cluster beside `task_get` and `task_project_process_name`
(`plugins/weft-local/pluginserver/bridge_daemon_dispatch_mcp.go`, reached
through `internal/pluginruntime/protocol_dispatch.go`). It is not a field on
`task_get`. `task_get` returns the task. Mixing a resolution into it would
make every task read depend on workflow resolution, and an older plugin would
start failing `task_get` rather than failing only the new ask.

Proposed name: `workflow_start_state`. The name is a proposal; the constant is
the single declaration site, and renaming it is a protocol change the wire pin
must show. Params: `task_id`, `status` (opaque, required), `recorded_state`
(opaque, optional — the escalation `workflow_state`, absent on enqueue).
Result: `start_state` (opaque string), `source` (one of `status_match`,
`recorded_state`, `initial`). `source` exists so a caller can tell a
deliberate fallback from a match without parsing the state. The host logs
`source` and does not branch on it. (Amendment 1 below adds a result field
that reports which workflow the plugin mapped against.)

The plugin resolves the workflow the same way the host does today
(`selectTaskWorkflow`: active project workflow, else the task's project
process name) and applies one rule: a non-empty `recorded_state` that names a
state wins; else a status that names a state wins; else the definition's
initial state. An empty status with no recorded state is the initial state,
`source=initial`, not an error. A workflow that cannot be resolved is an
error, as it is today. That sentence describes a plugin that was asked and
could not resolve. It does not describe a runtime with no daemon plugin to
ask. That case is the next section.

### No daemon owner: do not infer, and do not refuse the enqueue

`NewProtocolDispatchLifecycle` returns nil when the component router is nil
(`internal/pluginruntime/protocol_dispatch.go`). Enqueue then has no daemon
owner to ask. That is not a missing method. A missing method is a plugin that
answered `error_kind=method_not_found`. A nil lifecycle is a runtime that
wired neither the lifecycle nor the prerequisite policy, which enqueue already
treats as minimal / no-SDLC dispatch and does not refuse
(`internal/mcp/daemon_enqueue.go`). Refusing it would contradict the fail-closed
task's acceptance criterion that adhoc and no-plugin dispatch must not be
refused. There is also nothing to ask: `routeComponent` on a nil router
returns `component router is nil`, which is not a protocol decline.

The host does not fall back to status matching on this path. Copying
`task.Status` into `resolveWorkflowSpec` is the inference this record
removes, and a runtime with no plugin is the configuration a suite built
against the bundled plugin would not see. Three concrete cases, each already
reachable today:

1. **A workflow file resolves with no daemon owner.** `selectTaskWorkflow`
   reads the active project workflow through `ActiveProjectWorkflow` before it
   consults the lifecycle (`internal/mcp/daemon_enqueue_helpers.go`). An
   explicit `--workflow` also leaves `workflow != ""`, and enqueue then calls
   `resolveWorkflowSpec`. After this change that call returns `def.Initial`
   and does not take a start-state argument. The start state is the workflow
   file's initial state — a workflow-file fact, the same class as
   `ProcessYAML` and the terminal target, which the host already owns. It is
   not a status inference. The implementing cutover must test this arm: a
   project workflow file, or an explicit `--workflow`, with a nil
   `DispatchLifecycle`, enqueues a spec whose `StartState` is `def.Initial`
   and which was not chosen by matching `task.Status`.
2. **Nothing resolves a workflow.** `selectTaskWorkflow` returns `"", nil`
   when the resolver has no active file and the lifecycle is nil.
   `resolveTaskEnqueueWorkflow` then returns `noWorkflowHint` and enqueue
   submits with no workflow spec, so no gates run. That behavior stands. It
   is not a start-state decision, because there is no spec to put one on.
   Adhoc prompt enqueue is a different path: it skips the status copy
   entirely (`taskStatusForWorkflow` is set only on the existing-task branch)
   and attaches a spec only when a workflow was explicitly supplied. Do not
   treat "no plugin" and "adhoc prompt" as the same case.
3. **A workflow was named but nothing can load it.** `resolveWorkflowSpec`
   still returns `process resolver not configured` when `processResolver` is
   nil. An explicit `--workflow` with no resolver fails the enqueue. That is a
   missing workflow loader, not a missing status mapping, and it is not
   papered over with `def.Initial` from nowhere.

So the no-plugin rule is: do not ask, do not match status, do not refuse the
enqueue for lack of a plugin. If a workflow file is attached, start at its
initial state and test that. If no workflow resolves, enqueue without one, as
today. A nil resolver with a named workflow is still an error.

### Decline is not absence, and absence is not unavailability

Three outcomes are distinct, and the host must be able to tell them apart.

1. **Mapped.** The plugin returns a `start_state`. The host writes it onto
   `WorkflowEnqueueSpec.StartState` and does not consult `task.Status` again.
2. **Declined.** The plugin recognizes the method and refuses: the status is
   not one it owns, or it cannot resolve a workflow. That is a protocol error
   with a dedicated code (proposed `WORKFLOW_START_DECLINED`), not
   `NOT_FOUND`. The host surfaces it and does not enqueue. A decline is the
   plugin saying "this status is not mine to map," which is the signal a
   caller needs when a task from another lifecycle is dispatched against the
   wrong owner.
3. **Method absent.** The plugin has no handler.
   `plugins/weft-local/pluginserver/dispatcher.go` already returns
   `ProtocolError` code `NOT_FOUND` with `Details.error_kind=method_not_found`.
   `docs/architecture/gate-authoring-surfaces.md` is explicit that an unknown
   method is not unavailability: it fails closed. `core/gate` does not
   classify `METHOD_NOT_FOUND` or `UNKNOWN_METHOD` as unavailable. This ADR
   does not invent a fallback for that class.

The current MCP router cannot express (3) as distinct from any other plugin
error. `internal/pluginruntime/protocol_route.go` `routeComponent` wraps a
`ProtocolError` as `fmt.Errorf("%s plugin %s failed [%s]: %s", ...)`, keeping
the code in the text and dropping `Details`. A missing method and a declined
mapping would both arrive as a string containing `[NOT_FOUND]` unless decline
uses a different code — which is why decline gets its own code — and a missing
method would be indistinguishable from a task-not-found `NOT_FOUND` on some
other method. The implementation must preserve `error_kind` (or an equivalent
typed classifier) across `routeComponent` for this method. Reusing
`isMethodMissing` (`internal/plugin/auth_client.go`) is not sufficient: it
treats every `NOT_FOUND` as method-missing, and this protocol uses `NOT_FOUND`
for a missing task as well (`bridge_daemon_dispatch_mcp.go`). The classifier
for this ask matches `error_kind=method_not_found`, or code `METHOD_NOT_FOUND`
/ `UNKNOWN_METHOD`, and does not match a bare `NOT_FOUND`.

A missing method fails the enqueue or redispatch. It does not fall back to
`resolveWorkflowSpec`'s hint, and it does not fall back to copying
`task.Status`. A fallback would reintroduce the inference this ADR removes,
and it would do it only for the plugin that has not been upgraded — the one
configuration a test suite built against the bundled plugin would never see.
ADR 0003's rule applies: a plugin that does not serve the method is not a
plugin that serves it approximately.

No compatibility window is declared. The bundled plugin and the host ship
together. An installed plugin that has not implemented the method fails closed
with the missing-method error, naming the method. That is the upgrade signal.
A silent fallback would hide it.

### Both inference sites move in one change; the host alias is deleted

`resolveWorkflowSpec` loses its `startState` parameter and always returns
`def.Initial` as `StartState`. The hint comment in
`daemon_enqueue_helpers.go` is deleted, not rewritten. Callers that need a
non-initial start state obtain it from the plugin method and assign
`StartState` themselves. `buildRedispatchWorkflowSpec` stops reading
`task.Status` and stops overriding `StartState` from the escalation metadata;
it passes that metadata as `recorded_state` and uses the returned
`start_state`.

`normalizeWorkflowStateAlias` is deleted in the same change, not left as a
safety net. A host-side alias that rewrites two status names is the mapping,
under another name. Keeping it would mean the plugin's answer is then
second-guessed by a core function that knows `waiting_for_human` and
`escalated`. The worker's `refuseUnknownWorkflowState` stays. It is the
fail-closed check on an explicit lease start state, and ADR 0014 already drew
that line: the worker refuses an unknown explicit start state. This ADR does
not relax it. After this change the start state on the lease came from the
plugin, so a refusal names a plugin bug or a workflow file that changed
between resolution and run, which is the correct failure.

The stock `software-engineering` workflow is unaffected in outcome: its states
are its statuses, so the plugin's match returns the same string the hint
returns today. The custom-workflow case changes: a status that names no state
starts at the definition's initial state with `source=initial`, instead of
enqueue silently doing that and redispatch writing the status for the worker
to refuse.

### What the host still owns

The host still resolves which workflow file is active (ADR 0009:
`LoadProjectWorkflowFile` at call time) and still parses it to build
`WorkflowEnqueueSpec`, including `ProcessYAML` and the terminal target state.
Those are workflow-file facts, not status vocabulary. The plugin answer
replaces only the start-state choice. The host does not cache the mapping; a
long-lived process re-asks, consistent with ADR 0009's call-time read.

The host does not learn status names to do this. The method's params and
result are opaque strings. No status constant moves into `internal/mcp`,
`internal/daemon`, or `core/`.

### Rollout cost, decided without a measurement

Enqueue of an existing task already makes daemon-dispatch round trips before
`resolveWorkflowSpec`: `task_get` (`protocol_dispatch.go` `Get`) and, when no
project workflow is active, `task_project_process_name`. Redispatch adds task
reads of its own. One more request on that same channel is the cost of asking.

No latency measurement was taken for this decision. The published timeout
budget (`docs/architecture/daemon-stdio-protocol.md`) is a 10-minute outer
recovery envelope and a 30-second inner cloud HTTP timeout. Neither number is
a per-request cost, and neither says what a local stdio round trip costs. The
decision does not depend on that cost. The alternative — keeping the inference
in the host — is the defect, and it is not made acceptable by being faster.
If a later measurement shows the extra hop matters, the remedy is to fold the
ask into a method the host already calls on that path (`task_get` is the wrong
one, as above; `task_project_process_name` is the closer neighbor, since it
already resolves the workflow), not to move the mapping back. That fold is a
later change. This ADR chooses the separate method so the missing-method
failure stays confined to the new ask.

### Rejected alternatives

**Host-owned table.** A map in `internal/mcp` or `core/worker` from status
string to state string. Rejected: it is the vocabulary `lint-core-purity`
exists to keep out, it can only be correct for the bundled lifecycle, and
`normalizeWorkflowStateAlias` is the small version of it already causing the
confusion.

**Keep the hint, add a warning.** Rejected by ADR 0014's own framing and by
the gate-authoring precedent: a warn-and-continue is how the
unresolvable-binding class persisted. The operator's ruling on that class
(KB `838b4b73`) was that absence is expressed, not inferred from silence. A
status that maps to nothing is the plugin's fact to state, not a host log
line.

**Extend `task_get` with an optional `start_state`.** Rejected: couples task
read to workflow resolution, and turns a missing new field into an ambiguity
(older plugin omits it; host cannot tell "not computed" from "computed as
empty"). A new method has a missing-method signal. A new optional field does
not.

**Fallback to the hint when the method is absent.** Rejected above. It
preserves the defect for every plugin that has not upgraded and makes the
defect unreproducible against the bundled plugin.

**Interpret recorded `workflow_state` in the host and only ask the plugin
about `task.Status`.** Rejected: `workflow_state` is also a state name the
plugin resolved when it recorded the escalation. The host overriding
`StartState` from it is the second inference site, and splitting the rule
across the two processes means they can disagree. One rule, in the plugin.

## What this does not establish

- An implementation. No method, constant, handler, or caller change is made
  here.
- A change to the resumed-run re-entry rule. Redispatch still re-enters at the
  escalation state so the rejecting gates re-run
  (`docs/architecture/daemon-stdio-protocol.md`). This ADR moves who decides
  that the recorded state is a legal start state.
- A relaxation of the worker's fail-closed refusal of an explicit unknown
  start state (ADR 0014; `core/worker/workflow.go`
  `refuseUnknownWorkflowState`).
- A status validator, a typo detector, or a warning channel. The plugin either
  maps or declines. The host either receives a start state or fails the call.
- A latency budget. The extra hop is accepted without measurement, for the
  reason above. The 10-minute and 30-second figures in the protocol doc are
  timeout envelopes, not a measured round-trip cost.
- Cloud-plugin behavior. The hosted provider plugin is a separate repo. This ADR binds
  the host contract and the bundled plugin. An installed plugin that does not
  serve the method fails closed; it is not given a host-side approximation.
- A wholesale supersession of ADR 0014. This record amends it in place. The
  deferred host-inference ownership is replaced, and the stale release id on
  that sentence is corrected to an internal release. The accepted decision
  that the worker refuses an unknown explicit start state stands.
- A host-inference fallback for the no-plugin path. No daemon owner means the
  host does not match `task.Status`. A resolved workflow file starts at
  `def.Initial`. No resolved workflow means enqueue without a spec.
- That `source` is a wire contract other callers may branch on. It is a
  diagnostic. The host logs it.

## Verification when implemented

The proof is not a unit fixture whose process states were named to match the
mapping. ADR 0014 already recorded why: such a fixture cannot observe a
mismatch it was built to avoid. The discriminating arms are:

- Bundled `software-engineering`: enqueue of a task whose status names a state
  starts at that state, `source=status_match`. Same string as today.
- Custom process whose states are disjoint from statuses (the example workflow
  shape): enqueue starts at the definition initial, `source=initial`, and the
  lease `StartState` is that initial — not the status. Redispatch with an
  empty `workflow_state` does the same, where today it would write the status
  and the worker would refuse.
- Redispatch with `workflow_state` naming a real state: `start_state` is that
  state, `source=recorded_state`, and `task.Status` is not consulted.
- Plugin decline: a status the plugin refuses (dedicated code) fails the
  enqueue with the decline named, and no lease is submitted.
- Method absent: a plugin dispatcher that returns
  `error_kind=method_not_found` fails the enqueue, and the error is classified
  as method-missing rather than as a transport failure or as unavailability.
  The hint fallback is not reached. A bare `NOT_FOUND` from a different method
  is not classified as method-missing.
- No daemon owner, workflow file attached: a nil `DispatchLifecycle` with an
  active project workflow file, or an explicit `--workflow`, enqueues a spec
  whose `StartState` is `def.Initial`. The test must show the status was not
  matched — a status that happens to name a state still starts at the initial
  state. The enqueue is not refused.
- No daemon owner, nothing resolves: a nil lifecycle and no active workflow
  file enqueue with no workflow spec and `noWorkflowHint`. No start state is
  invented. Adhoc prompt enqueue without an explicit workflow is the same
  outcome by a different branch, and is not this arm.
- Alias gone: a definition that has `escalated` but not `waiting_for_human`,
  given a lease start state of `waiting_for_human`, is refused by the worker.
  Today `normalizeWorkflowStateAlias` would rewrite it.

---

# Amendment 1 — the answer names the workflow it was mapped against

- **Status:** Accepted (2026-09-30); operator-ratified 2026-10-01, with the record it amends
- **Amends:** the result shape in "The plugin owns the mapping; the host asks".

## Why

The host and the plugin each resolve a workflow for the same dispatch. The
host resolves the one it enqueues, and the plugin resolves the one it maps
the status against. Nothing forced those two to be the same definition. With
no project process file and an explicit workflow name that differed from the
project's configured process, the host enqueued one workflow carrying a start
state the plugin had derived from another. The enqueue reported success, and
the worker then refused a state the lease's own process does not declare. The
failure was closed, but it surfaced at the wrong layer and after the dispatch
had been accepted.

## Decision

The result also carries `process_name`: the name of the definition the plugin
actually mapped against, meaning the RESOLVED definition's name and not the
name either side requested. A project process file wins inside the loader
whatever name was asked for, so a requested name is not evidence of what was
resolved. The exact result fields are pinned in
`internal/daemon/daemonproto/wire_pin_test.go`. That test, not this text, is
the field list.

The host compares `process_name` with the resolved definition it is
enqueuing, taken from the same resolution that built the spec. It REFUSES the
enqueue or redispatch when the two differ, and also when the plugin reports
no name. An answer whose workflow cannot be shown to match is not a pass.

No host-resolved workflow identity travels to the plugin. The request params
are unchanged. The plugin still resolves the workflow itself and still owns
the status-to-state mapping. The host learns only which definition the answer
belongs to, and uses that solely to refuse a mismatch.
