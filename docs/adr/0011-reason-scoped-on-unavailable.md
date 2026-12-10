# ADR 0011 — Reason-scoped worker evaluator availability

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Status: Accepted (2026-09-20); operator-ratified 2026-09-20, implementing human ruling
`11b8580b-ed41-4c57-9507-75aa0ea276de` for an internal task.

## Context

ADR 0010's stock unconditional review opt-outs also allowed a declared but dead
review provider to complete work. The ruling refines lineage `c04c9e78` →
`f08596d8` → `11b8580b`: inventory absence and evaluator failure need separate
runtime treatment. KB `fd12fc07-01ab-4d99-ac1b-13b3ec786009` says inability to
evaluate is not a PASS. KB `838b4b73-52e9-4d64-b0cf-6a3841c9c740` retains hard
authoring errors for unresolved names without explicit authoring waivers.

## Decision

Add scalar `on_unavailable: allow_if_unresolved` to the single accepted set in
`core/process.AcceptedOnUnavailable`. Stock design_review/code_review use it.
It resolves to pass only for class `unresolved`, otherwise escalate. Existing
pass/fail/escalate remain reason-agnostic; omitted policy defaults to escalate.
`GateBinding.UnavailablePolicy` returns the configured token (or default).
Release plan_review/release_shipped bindings retain their existing default.

`core/gate` owns the vocabulary and two shared functions:

```go
type UnavailabilityClass string
// UnavailabilityUnresolved = "unresolved"
// UnavailabilityUnavailable = "unavailable"
type EvaluationInventory struct {
    GatesOwnerDeclares bool
    ReviewOwnerDeclares bool
    HasReviewProvider bool
}
func ClassifyUnavailability(context.Context, error, *EvaluationInventory) (UnavailabilityClass, string)
func ResolveUnavailablePolicy(string, UnavailabilityClass) (string, error)
```

The classifier first delegates eligibility/reason to unchanged
`ClassifyEvaluationError`. Ineligible failures remain hard errors: cancellation,
malformed evidence/results, unsupported methods and ordinary refusals cannot be
waived. For eligible failures a complete inventory snapshot yields unavailable
if either active owner declares the gate, otherwise unresolved. Review-provider
presence alone is insufficient: a failed route-4 undeclared-name fallback is
unresolved. Declared missing handlers remain unavailable, even with reason
provider_unavailable. ADR 0003's declaration-versus-callability boundary holds.

The adapter snapshots facts before non-local dispatch and annotates eligible
errors with `EvaluationError.Class`, preserving the original error chain and
reason. Nil inventory consumes a valid annotation; missing/unknown annotations
conservatively yield unavailable. The consumer rechecks context eligibility.
`core/worker` resolves policy through the shared helper before recording/action.
Task 2590 consumes these same functions in RunnerRuntime; that integration is
separate and this change does not edit `core/executor/runtime.go`.

`GateEvaluationRecord.UnavailabilityClass` serializes as optional
`unavailability_class`. Audit notes and escalation metadata use exactly
`unresolved` or `unavailable`, without normalization. Existing unavailable_reason
values remain unchanged. Policy pass records outcome=unavailable, Passed=false,
policy_action=pass. The additive JSON field needs no DDL or schema-version bump;
historical missing fields are readable but are not evidence of absence.
`allow_unresolved` remains authoring-time-only. ADR 0010 routing order and
synchronous transition behavior are unchanged.

## Alternatives

- Unconditional stock pass: rejected because it waives declared failures.
- Runtime-effective allow_unresolved: rejected by the human ruling.
- Policy maps/composites: unnecessary; strict scalar parsing and generated docs
  already share an accepted set.
- Inferring absence from provider_unavailable or attempted routing: incorrect;
  a declared missing handler and an absent name can have the same reason.
- Host-specific classification or duplicated consumer policy switches: would
  fork authority. Core owns only neutral facts and policy vocabulary.

## Consequences

Bundled-only stock workers record code_review unresolved/provider_unavailable/pass
and complete. A declared dead review provider records
unavailable/transport_failure/escalate and escalates. Real dispatch tests cover
both, reopening audit/escalation stores; deterministic catalog gates still run.
The stock todo path does not visit design_ready, so a canonical workflow-definition
test covers design_review's binding. The dead-provider test waits for completed
or escalated and reports code_review explicitly if the task incorrectly completes.

Cloud sinks need a matching core dependency to retain the additive field; local
persistence tests do not establish remote durability. Generator and bundled
staging guards protect shipped workflow/data/doc parity. Supervisor-owned
classifier mutation and pre-fix control runs are separate validation.
