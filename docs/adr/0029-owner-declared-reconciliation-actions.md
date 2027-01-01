# ADR 0029 — Route explicitly authorized reconciliation actions to their owner

Status: Accepted (2026-12-31); operator-ratified 2026-12-31.

This decision amends [ADR 0028](0028-report-only-reconciliation.md) §§1, 3–6.
It permits an explicit request to submit work for a finding through its
owner. Observation remains read-only. The reconciler never runs a remedy,
records a gate evaluation, approves a transition or advances an entity.

## Finish the report before acting

Keep `reconcile.Run`, the v1 observation protocol and the default CLI behavior
unchanged. The host must complete the inquiry, including runtime findings,
workflow comparison and final ownership checks, before calling
`reconcile.Act` with the report and its original snapshot identity. An earlier
finding cannot trigger work while a later observation can invalidate the report.
A zero `ActionRequest` returns that report without even calling the action owner.
Only `Act: true` opts in (the CLI's explicit `--apply` flag). A configured owner,
a previous request or the caller's credentials cannot opt in implicitly.

The host binds the adapter to the authenticated scope, pinned daemon and
independently checked storage owner. It accepts no owner, snapshot, action,
key or saved report from the caller. Only an authenticated owning plugin can
declare an `Item.Action` for an exact finding. This field is in-process only
and excluded from JSON. The action transport must negotiate support separately,
use strict request and response codecs and prove compatibility before use.
Old providers continue to supply observations and display advice.

For explicit `--apply`, the same active plugin must own daemon and storage
and declare `daemon:reconcile-v1` and `daemon:reconcile-runtime-v1`.
Accept `daemon:reconcile-actions-v1` at exactly `local` trust (including
weft-local) or `cloud` trust for an authenticated cloud owner. Both can
authorize the subject and enforce the signed condition at claim. The trust
declaration alone grants no access. Worker lifecycle and remote enqueue
capabilities do not determine eligibility. Dispatch always runs synchronously
on the calling host through ad hoc placement.

## What qualifies

The declaration gives a supported typed operation, an opaque subject reference
and exactly `agent` authority. The subject may differ from the observed entity.
The owner must verify the relationship and readiness. Its revision must cover
the relevant evidence, including subject selection. An operation must be
idempotent under durable admission and must have no lifecycle advancement
as its reconciliation effect.

Keep every item in order. Skip missing, unknown, malformed or operator-only
declarations, conflicting operator or invalid advice and incomplete checks
other than explicitly declared expensive checks. An expensive check still
needs a separate safe action. No advice is required to grant an action.
Commands are untrusted display text. Never parse, interpolate, execute or
pass them to admission. No inference from descriptions, gate names, severity,
runtime gaps or absence of findings can authorize an operation. Operator
work remains with the operator.

## Who performs the work

Core projects candidates by value and routes them in item order. It knows
only the neutral operation `dispatch`. The first use is a ready task selected
by the plugin. The host adapter uses [the existing dispatch service](../architecture.md#dispatch-and-placement)
(`internal/daemon/dispatch.Service`) with explicit default placement `adhoc`.
Use the owner-confirmed stored subject, ordinary prerequisite and coordination
checks, host lease authority, shared runner, gates and finalizer. No force,
direct executor call or alternate submission path is allowed. Subsequent
lifecycle effects belong to the normal authorized workflow.

For dispatch-backed observations and the dispatched subject, use the active
project resolver and original workflow bytes under [ADR 0009](0009-active-project-workflow-dispatch.md).
Compare each with its own authorized definition. A parent with a fixed
lifecycle keeps its owner's definition. The plugin still maps state.

## Prevent stale work

1. Before any admission, `Preflight` must check **all** candidates without
   effects. Match each declaration to the canonical source and occurrence,
   including the selected edge and binding or run, and verify current state,
   evidence, workflow bytes, subject readiness, read and act permissions and
   live bindings. Core compares the fresh entity, opaque revision and definition
   digest with the original. Any mismatch anywhere refuses the batch as
   `snapshot_mismatch`. Loss of authority, missing required evidence, cancellation
   or a [latched restart](../architecture/daemon-owner-bindings.md) stops the
   batch. Preserve the restart cause intact. Never switch owners or silently
   refresh a stale request.
2. `Admit` must fence those checks again at the first effect for each operation
   using conditional admission or an equivalent owner grant. Refuse before
   effects if this cannot be guaranteed. A preflight read alone can race a
   change. A later loss stops the current and remaining admissions. Preserve
   earlier receipts when a prior dispatch changes the evidence. A settled
   sibling may leave the frozen roster. Recheck the parent scope and all
   outstanding candidates. Never add newly ready work.
   There is no batch rollback. Restart when required and obtain a fresh inquiry.

## One occurrence and its evidence

Within a stable project, store and owner namespace use the existing
[dispatch admission authority](0020-run-identity-and-dispatch-placement.md).
Supply the producer admission key explicitly. Prefix `reconcile:v1:` to the
lowercase SHA-256 hex digest of an ordered tuple of entity kind, entity ID,
revision, operation kind, subject kind and subject ID. Encode each as decimal
byte length, a colon and the exact bytes. Order, command text, target state,
caller and retry time never create another occurrence. Freeze placement,
definition and execution inputs. Refuse conflicting reuse of a key.

Core collapses duplicate eligible findings within one report. The owner must
serialize concurrent requests and durably associate a single operation with
the key across restarts. Record intent before submission and correlate the
outcome with the same key. Audit authenticated actor and scope, owner, entity
and revision, definition digest, finding origin, action, subject, placement,
time, run ID when assigned and outcome. Use admission and run evidence and
exclude commands, credentials and raw diagnostics.

A performed receipt must confirm success and return the matching key and a
durable audit reference. For synchronous ad hoc dispatch require a successful
outcome. A reservation, run ID or `ErrDispatchReplay` alone proves no success.
A verified prior success is a skip linked to its receipt. A definitive
individual placement refusal or settled unsuccessful outcome
is reported with its diagnostic and does not prevent independent admissions.
Uncertain delivery or unconfirmed audit stops further work. Inspect the existing key and
run under authorized recovery. Never mint a replacement key to escape uncertainty.

## Outcomes and exit codes

Return outcomes alongside the original findings in order. Distinguish
performed, skipped with reason, failed and eligible but not attempted after
a stop. Preserve receipts for authorized inspection. A preflight refusal
returns no report. Never reveal revoked data. The CLI emits at most
one JSON object. Failure takes precedence over skips.

| Act exit | Meaning |
| --- | --- |
| 0 | All actions performed successfully, including an empty list. |
| 2 | Some or all items skipped, including duplicates and confirmed replays, with no failure. |
| 1 | An action failed, its outcome is uncertain, or the request was refused or interrupted. |

Dry run retains ADR 0028's exits of 0 for a report including ordinary findings,
2 for incomplete gate evaluation due to error and 1 for refusal or operational
failure. No outcome authorizes a transition.

The optional `daemon:reconcile-actions-v1` capability binds an ordered
subject list to a particular observation. Each subject supplies a skip reason
or an agent dispatch declaration. The host expands that occurrence privately
for `Act` and joins results back to the original report in an `actions` array.
The host admission journal freezes the owner condition with the dispatch.
The plugin rechecks it under the signed reserve transaction before claiming.
