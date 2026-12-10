# ADR 0010 — Worker gate routing and fail-closed policy per binding

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Status: Accepted; operator-ratified 2026-09-20; amended by human ruling `f08596d8-cf5c-4ad7-bd3d-6bf053dfc8d6`
(2026-09-19), refining `c04c9e78-c32b-4a5b-aa36-d6c3a6e484d3`, for an internal task. The review-binding opt-out form is transitional per KB
`11b8580b-ed41-4c57-9507-75aa0ea276de` and is to be replaced by an internal task.
Implemented in [ADR 0011](0011-reason-scoped-on-unavailable.md).

## Context

`internal/cli/daemon_worker.go::buildGateRunner` selected `passGateRunner`
when `ProcessGateRouter.HasReviewProvider()` was false. That runner returned
`Accepted: true` for every binding without evaluating a gate. Bundled
weft-local declares storage, gates, patterns and daemon components, but no
review component. Its `bundle.metadata.producer_names` are provenance names,
not executable components. A stock worker therefore silently accepted gates.

At the supervisor's pre-route measurement, the worker adapter had exactly two routes: explicitly registered local gates
(`review_clean`) and the active review provider's `review.evaluate` through
`internal/plugin/gate_router.go`. There was no worker `gates.evaluate` route.
Commit `107f353f` (v10 P4 T2a) removed the in-process verification and acceptance
runners and claimed in the comment that these gates were routed through
`gates.evaluate`; that route was never built.

The supervisor's bundled-only measurement distinguishes the surfaces:
`weft gate run verification --evidence '{}'` exits 2 (`GATE_FAILED`, evaluated),
`acceptance_check` exits 0, and `design_review`/`code_review` exit 3
(`GATE_NOT_FOUND`). The first two are callable through the local stdio catalog,
but none of these four gates was callable through a bundled-only worker at that revision.
The three bindings on `in_progress -> verified` are evaluated after the work
state by `runWorkStage`/`findGateAhead` even though `auto` is false.

The initial four-way stock opt-out shipped in PR #1147 (`cc9af6a6`). Human
ruling `f08596d8-cf5c-4ad7-bd3d-6bf053dfc8d6` rejects it: build the missing
route in this task and retain opt-outs only for the review-only bindings.
Deferring the route would leave bundled-only workers evaluating zero stock gates.

This change belongs to worker startup/adaptation and the host plugin protocol
client bounded context. Stock policy belongs to `sdlc-contract` workflow data;
gate-name spelling belongs to the plugin registry. Core owns neither SDLC policy
nor gate names.

## Decision

Retire `passGateRunner`. Always build `PluginGateRunnerAdapter`, retaining
local `review_clean`. For each gate, select in this order:

1. Run a registered local gate directly.
2. If the active review owner declares the exact name, call `review.evaluate`.
3. Otherwise, if the active gates owner declares the name in `bundle.gates`,
   call `gates.evaluate`.
4. Otherwise, if a review provider is active, forward the name unchanged to
   `review.evaluate`. This preserves existing undeclared-name pass-through.
5. Otherwise return `ProviderUnavailableError(name)`, a
   `core/gate.EvaluationError` with reason `provider_unavailable`.

Log the selected route for each gate. No separator normalization or fallback
from an attempted evaluation to another provider is introduced.
`ComponentRouter.OwnerDeclaresGate` uses the same active-owner lookup as routing;
review declarations use the existing component-local `declaredReviewGateTypes`
reader (`handles_gate_types`, else legacy `config.types`). The direct CLI's
`--surface auto` shares this reader; it still refuses ambiguous dual declarations
rather than adopting the worker's review-first policy.

`internal/plugin/gates_evaluate.go` owns the shared protocol client:
`EvaluateGatesComponent`, backed by `EvaluateGateComponent`, `GateRequestParams`
and `DecodeGateResult`. This is the bounded context already housing the
`review.evaluate` client (`ProcessGateRouter`), not core worker policy.
`weft gate run` uses the same client and retains its envelope and exit logic.
Catalog wire params are `{gate_name, evidence_json}`, with the latter a JSON
object encoded as a string. The worker marshals `WorkflowGateInput` or its
pointer directly: its `root`, `task_id`, `title`, `description`, `acceptance`
JSON tags are the shared producer/consumer contract, not a second host field map.
Raw JSON/bytes and maps pass through as objects; other payload types, nulls and
non-object evidence are hard errors. The consumer remains the plugin's
`runtimeGateAdapter.decodeInput`.

The client requires a boolean `passed`, a matching `gate_name`, and a violations
array for catalog results. It preserves the raw result for CLI presentation.
The worker converts catalog results neutrally (Passed, GateName, Violations),
without a review-specific decoder, and aggregates them like review results.

Failures preserve protocol diagnostics. An absent active gates owner returns
`EvaluationError{Reason: "provider_unavailable"}`. `UNKNOWN_GATE` or
`error_kind=gate_not_found` becomes that same outer class wrapping exported
`*plugin.GateNotFoundError{Gate, Provider, Available}`, which in turn retains
the protocol error. The worker can apply its existing policy while CLI callers
still emit exit 3. Transport/timeout/crash/startup failures retain the existing
neutral classes through `NormalizeGateEvaluationError` and the core classifier.
Malformed evidence, unsupported method, and malformed result remain unclassified
hard errors, preserving CLI exits 4/6/7. No changes to the core classifier or
worker policy application are needed.

See [ADR 0011](0011-reason-scoped-on-unavailable.md) for the superseding
reason-scoped policy and stock binding values in the following historical account.

`core/gate.ClassifyEvaluationError` recognizes that reason. The existing
`core/worker` unavailable path durably records `outcome=unavailable`,
`unavailable_reason=provider_unavailable`, and `policy_action`, then applies
the binding's `on_unavailable` policy. Absence means `escalate`; absence is
never an accepted gate verdict. Refusing worker startup and accepting with an
escalation were rejected by the operator.

The shipped `software-engineering.yaml` explicitly opts out only the two
review-only bindings with `on_unavailable: pass`. Each has an adjacent YAML
comment explaining the reason; no other lifecycle receives an opt-out.

| Binding | Transition | Policy | Reason on bundled-only workers |
|---|---|---|---|
| `design_review` | `design_ready -> ready_for_implementation` | `pass` | Served only by a review provider; bundled weft-local declares no review component. |
| `code_review` | `in_progress -> verified` | `pass` | Served only by a review provider; bundled weft-local declares no review component. |

The `on_unavailable: pass` form on `design_review` and `code_review` is
reason-agnostic: on an install whose review provider is active but fails to
answer (for example, `transport_failure` or `evaluation_deadline`), these two
bindings record `outcome=unavailable` and `policy_action=pass` instead of
escalating — the loosening for cloud installs measured by the supervisor.
The operator ruled in KB `11b8580b-ed41-4c57-9507-75aa0ea276de` to replace this
form with a reason-scoped `on_unavailable` value in an internal task:
pass only when the gate is absent from the active inventory; a declared provider
that fails to answer still follows `on_unavailable`, defaulting to `escalate`.
Accepting the loosening and making `allow_unresolved` runtime-effective were
rejected. Until that task lands, the two lines are transitional and must not be
copied as a pattern into other workflows.

Superseded by [ADR 0011](0011-reason-scoped-on-unavailable.md): the stock bindings now carry `allow_if_unresolved`.

Keep the existing `allow_unresolved` reasons for `design_review` and
`code_review`. That key is authoring-time inventory policy only; it cannot
substitute for `on_unavailable`. Release bindings `plan_review` and
`release_shipped` are used by the release transition path and remain unchanged.

Canonical aggregate registry spelling is underscore: rename both map keys
and `Name` fields in `gateprovider.SDLCGateProvider` from `design-review` to
`design_review`, `code-review` to `code_review`, and `plan-review` to
`plan_review`. No separator-normalizing lookup is introduced. A test walks
every canonical workflow YAML, uses the real process parser, and resolves
each binding against the union of the process-specific initialized registry
and `gatecatalog.Entries`. Empty file or binding inventories fail loudly.
This is a spelling check, not evidence of worker reachability across surfaces.

## Consequences and affected install shapes

- **Bundled-only local:** verification and acceptance_check now evaluate through
  the active weft-local gates owner. Only design_review and code_review record
  unavailable/pass when encountered. Custom catalog bindings also evaluate;
  unserved custom bindings with absent policy escalate.
- **Cloud-active / both installed:** declared review names use the selected
  review owner; unclaimed catalog names use the active gates owner. The sibling
  The hosted provider plugin's manifest inspected for this amendment declares
  review and patterns, but no gates component, so bundled weft-local remains the
  gates owner with that manifest. If a cloud manifest also declares gates and
  wins by source precedence, that hosted provider plugin owns gates: neither this route nor
  its failures fall back to bundled weft-local. Its own `bundle.gates` controls
  catalog selection. Undeclared names still go to an active review provider.
  Behavior with the hosted provider was not measured here; the supervisor-measured
  loosening from the transitional review opt-outs is described in the
  reason-agnostic policy paragraph under [Decision](#decision).
- **No active evaluator for a name:** the binding's unavailable policy applies.
  This does not make an install lacking storage/daemon providers runnable.

`TestBuildGateRunnerNoReviewProvider` covers the typed error and retained local
route; `TestBuildGateRunnerActiveGatesOwner` covers active catalog routing.
`TestCatalogGateRoute`, `TestCatalogGateFailures`, `TestCatalogGateRoutePrecedence`
and `TestCatalogGateEvidenceTypes` cover evidence, result propagation and failure
classes. `TestWorkflowGateBindingsResolve` still checks canonical spellings.

`TestAFBundledOnlyStockWorkflow` selects `process_name=software-engineering` via
the projects API, with both file tiers absent, and checks the dispatched bytes
against the bundled workflow. The stock todo→completed path encounters
verification, acceptance_check and code_review; **design_review is not exercised**:
design_ready is reached from needs_design, not this path.
`TestAFBundledOnlyAbsentOptOutEscalates` retains the unserved-gate control.
`TestAFBundledOnlyCustomVerification` binds `verification` with an empty gate body
and no unavailable opt-out in tier 1, dispatching through the shared loader
([ADR 0009](0009-active-project-workflow-dispatch.md)).

The unseeded ephemeral sandbox was measured rejecting verification:
`go build ./...` reported that the directory prefix did not contain a main module.
The fixture executor now writes a dependency-free Go module, `answer.go`, and
`answer_test.go` inside its provisioned `weft-ws-<task>-*` cwd, not the project
root. The real gate's `go test` writes its cwd to a fixture observation file;
the test checks that this equals the executor cwd. Verification passes with no
findings; acceptance_check passes with its actual INFO finding that the non-git
workspace has no inspectable diff. That is a real deterministic gate verdict,
not an unavailable policy pass, and does not prove acceptance coverage for a git
change set. Stock and custom tasks complete; the audit assertions require real
passed/none rows and the stock code_review unavailable/pass row.

The pre-fix control builds the host from an archived `cc9af6a6` tree with the
new stock test and the unchanged bundled plugin binary. Its stock workflow
still has four opt-outs; the three encountered gates all record unavailable/pass,
and the new verification/acceptance assertions fail.

Mutation evidence: disabling the catalog branch while retaining the tests makes
stock and custom verification record unavailable/escalate and fail. Since that
stops the sequence before acceptance_check, a second mutation disables only its
catalog route: verification passes, acceptance_check records unavailable/escalate,
and the stock assertion fails. Both mutations are restored with `cp` and checked
byte-for-byte with `cmp` before the passing run. Neither mutation changes policy.

## What this does not establish

[ADR 0003](0003-retire-pattern-transport.md) still applies: a declaration is
not proof of a callable handler. `Orchestrator.RequestTransition` and
`core/transition.Run` already fail closed and are untouched. The orchestrator's
missing-gate fallback returns rejection rather than acceptance. This ADR does
not establish that stock task-service transitions consult an orchestrator. The
e2e proves callable verification/acceptance_check only on this fixture; catalog
presence does not certify other handlers or cloud behavior.

Sibling surfaces deliberately unchanged: `internal/plugin/router.go`'s
`ReviewGateForType` legacy `<type>-review` fallback and
`normalizeReviewGateToken`; `plugins/weft-local/review/skipped.go` accepts both
spellings for diagnostic provenance. Session-string, opaque protocol-name,
and fake-registry tests keep their own vocabulary.

## Related

- KB `11b8580b-ed41-4c57-9507-75aa0ea276de` (2026-09-20, human): replace the
  reason-agnostic review opt-out form with a reason-scoped `on_unavailable` value.
  (implemented; see [ADR 0011](0011-reason-scoped-on-unavailable.md))
- An internal task: design and implement that reason-scoped value,
  replacing the two transitional stock review opt-outs.
  (implemented; see [ADR 0011](0011-reason-scoped-on-unavailable.md))
- KB `f08596d8-cf5c-4ad7-bd3d-6bf053dfc8d6` (2026-09-19, human): build the
  catalog route in this task; only design_review/code_review opt out.
- KB `c04c9e78-c32b-4a5b-aa36-d6c3a6e484d3` (2026-09-19, human): fail closed
  per binding with explicit shipped opt-outs; initial ruling, refined above.
- KB `fd12fc07-01ab-4d99-ac1b-13b3ec786009`: inability to evaluate is not PASS.
- KB `838b4b73-52e9-4d64-b0cf-6a3841c9c740`: unresolved binding names require
  an explicit author-written waiver; this worker fix does not weaken it.
- [ADR 0004](0004-gate-configuration-contract.md),
  [ADR 0008](0008-review-owner-ranks-by-declared-gate-types.md), and
  [gate authoring surfaces](../architecture/gate-authoring-surfaces.md).
