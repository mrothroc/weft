# ADR 0008 — Review ownership ranks by declared gate types

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Status: Accepted; operator-ratified 2026-09-20; implements the operator ruling for an internal task.

## Context

`declaredOwnershipForComponents` in `internal/plugin/manager_reconcile.go`
breaks equal-source-rank review ties alphabetically. On the supervisor's
unmodified `37ce351e` binary (`vcs.modified=false`), two project-local stdio
fixtures exposed the consequence: `aaa-review-empty` declared an enabled
review component without types, while `bbb-review-typed` declared
`code_review` and `design_review`. The empty owner won; `weft workflow show`
exited 0 with two unresolved-gate warnings and `available gates: (none)`.
`weft gate run code_review --evidence '{}'` exited 3 with `GATE_NOT_FOUND`,
surface `gates`, provider `weft-local`. Renaming the empty plugin to
`zzz-review-empty` made the typed provider win: zero workflow warnings and
exit 0, `GATE_PASSED`, surface `review`, provider `bbb-review-typed`.
Both the empty-owner install and the bundled-only control allowed ordinary
CLI boot (exit 0); the bundled-only gate probe exited 3.

Name order is not a defensible selection policy for a component carrying a
gate vocabulary: it can discard every declared gate despite an available
candidate. This is declaration-based selection, bounded by
[ADR 0003](0003-retire-pattern-transport.md): a declaration is not proof of a
callable handler.

## Decision

At equal source rank, review candidates rank by **count of declared gate
types**, descending, before name. The named deciding rule is
`declared_gate_types`: more types outrank fewer, zero last, and name remains
the final tie-break. Source rank still dominates. Ranking and static inventory
share one component-local reader: `handles_gate_types`, falling back to legacy
`config.types` when the typed list is empty; never `Manifest.GateTypes()`'s
manifest-wide reader. Authentication's credential preference and other
components' selection remain unchanged.

After applying activation/deactivation transitions, `Reconcile` returns a
typed error if the selected review owner declares zero gate types. It names
the plugin, missing declaration, and remedies: declare `handles_gate_types`
or exclude the plugin with `plugins_disabled`. Ownership remains published;
CLI/MCP app boot, `weft worker`, and `weft scheduler` refuse on this error.
An activation failure keeps its existing cause and is not misreported as an
empty active owner; any independent reconcile error is preserved alongside
the diagnostic.

This implements human decision `502c8f36-569a-4f3a-a43e-876eeb6477bb`
(2026-09-18), applying `fd12fc07-01ab-4d99-ac1b-13b3ec786009`: inability to
evaluate must fail closed and surface to the caller, not merely a headless
log. No review declarer at all is outside this diagnostic and remains owned
by an internal task.

## Alternatives

- Keep alphabetical selection and warn: rejected under `fd12fc07`; a log line
  does not surface a refusal to the caller.
- Drop the empty owner and select the next candidate: silently changes
  ownership; with a single declarer this manufactures a no-provider state
  that currently reaches the worker's pass-through gate runner, failing open.
- Prefer presence alone: two typed declarers with different vocabulary sizes
  would still discard gate names solely by name order; count makes that
  choice explicable. Count does not imply one vocabulary contains another.

## Consequences

1. Two equal-rank review declarers, alphabetically first untyped: the typed
   declarer now wins (the motivating weft-review + hosted provider plugin shape).
2. Two equal-rank typed review declarers with different counts: the larger
   vocabulary wins; previously name decided. Equal counts still use name.
3. A single review declarer with zero types, including the weft-review-alone
   install used by a downstream deployment: **boot now refuses** until its manifest declares
   `handles_gate_types` (cloud-repo release an internal release (AD)) or
   the operator excludes it through `plugins_disabled`.
4. Declarers at different source ranks: selection is unchanged. A higher-rank
   empty review owner still wins, then triggers the boot refusal.
5. No review declarer: unchanged, including the worker fallback tracked by
   an internal task.
6. Non-review components: unchanged.

This ADR does not establish that a selected owner's declared gates are
callable, correct, or sufficient for every workflow (ADR 0003); it establishes
an explicit ownership rule and refusal of an empty selected vocabulary.
