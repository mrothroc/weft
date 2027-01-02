# Gate authoring surfaces

How a workflow author reaches weft's gate machinery, what each surface checks,
and what it deliberately does not. Written after release AE
("gate authoring for non-SDLC users", PRs #1122–#1127), which began with an
external user's report that every surface a non-SDLC author touches — the
validator, the shipped example, the overview doc — taught or tolerated a gate
shape that resolved to nothing, and ended with a capstone
(`test/e2e/capstones/ae_capstone_test.go`) proving the four fixes converge in one
assembled binary.

This document is reasoning. Every derivable fact it depends on — the gate
inventory, each gate's evidence contract, the script-output contract, the exit
codes — lives in source and is generated or pinned from there; where this text
names one, it points at the source rather than restating the value.

## Three executable surfaces, and the metadata that is not one

Gate *names* can be declared in several places, and the places are not
interchangeable. ADR 0003 states the rule this section applies: **a
declaration is not proof of a callable handler.**

| Surface | What it is | Where it is fed from | Executable? |
|---|---|---|---|
| host in-process `internal/process.GateRegistry` | gates the host itself constructs for the SDLC lifecycles | `plugins/weft-local/gateprovider` and the lifecycle initializers in `plugins/weft-local/internal/runtimeinit` | yes — aggregate names are plugin-owned and use underscores (`design_review`, `code_review`, `plan_review`); the host does not enumerate them |
| plugin stdio `gates.evaluate` | the direct gate protocol a plugin serves over the transport | `plugins/weft-local/internal/gatecatalog` (`buildGateRegistry`, exact map lookup) | yes — direct CLI and worker catalog route share `internal/plugin/gates_evaluate.go` |
| provider `review.evaluate` | a review provider's gate dispatch, binding name forwarded unchanged | the selected `review` component owner | yes — worker route for declared review names and undeclared-name fallback |
| manifest `bundle.gates` | a plugin's static list of the names its `gates` component serves | **generated** from `gatecatalog.Entries` by `plugins/weft-local/internal/tools/gengateinventory` | **no** — inventory only |
| manifest `review.handles_gate_types` | a review provider's static list of the gate types it judges | the provider's manifest | **no** — inventory only, but the host routes those names to `review.evaluate` |

Unioning the executable surfaces as if they were one would certify
reachability nobody has. Each has its own names, factories and initialization;
the validator and `weft gate run` below treat them separately.

Both `gates.evaluate` and `review.evaluate` require the provider's result to
echo the request's nonempty `gate_name` exactly (KB `d3f08e88`). For a workflow
this is the binding name. A review provider can use `type` to select what it
evaluates, and still echoes the binding from `gate_name` in the result. The
host rejects a missing or different name with `INVALID_RESULT` before using
the verdict. This is a hard evaluation error outside `on_unavailable` policy.
See the [plugin gate evaluation contract](../../specs/plugin/http-transport.md#same-gate-evaluation-stdio-vs-http)
and the [routed review request envelope](gate-route-envelope.md).

## Stored-task compatibility

`weft workflow show` and dispatch check the selected workflow with the storage
provider when it advertises `storage:task-workflow-validation-v1`. With
weft-local, a work state such as `running` can leave a stored task in
`in_progress`. Completion needs a reachable, nonterminal `in_progress` state
and a legal success target. A `status_projection` on a route alone cannot
supply the missing state.

If you see `workflow_status_unmappable`, rename the work state to
`in_progress` and update its references, or keep the work name and add a
reachable `in_progress` state with a legal transition to success. Run
`weft workflow show` again. Dispatch refuses incompatible stored tasks
before launching an engine, even with `--force`. Taskless ad hoc execution
does not require a storage mapping.

## Authoring time: static inventory validation

`weft workflow show` validates a workflow file in two passes after parsing:

1. **Tier-1 body rejection.** A tier-1 `.weft/process.yaml` may not carry any
   non-empty gate body. This is the same exported function the runtime loader
   applies (`core/process.RejectUnsupportedProjectGateBodies`), so the
   authoring CLI and the runtime agree; before AE the CLI accepted files the
   loader refused. What each gate field means at each tier is
   [**ADR 0004**](../adr/0004-gate-configuration-contract.md).
2. **Static inventory membership.** Every `gate_bindings[].gate` must appear in
   the union of the active plugins' `bundle.gates` and the selected `review`
   owner's `handles_gate_types` (`internal/plugin.StaticGateInventory`,
   `core/process.ValidateGateInventory`). The inventory is read from
   manifests — no plugin process is consulted — and the refusal names the
   gate, each declaring plugin and component, and the available names, so an
   author whose plugin is simply not installed can tell that from a typo.

   The runtime registry follows the same "selected owner only" rule:
   `activeReviewGateTypes` (`internal/app/app_services.go`) reads only the selected
   `review` owner's manifest and registers those names. A selected owner that
   declares no `handles_gate_types` therefore registers none, and every stock
   `design_review`/`code_review` binding becomes unresolvable; an alphabetical
   ownership tie once produced exactly that ([ADR 0008](../adr/0008-review-owner-ranks-by-declared-gate-types.md)).
   A losing candidate's names are not routable, so neither surface counts them.

`weft tasks dispatch` now resolves the active file tier through the same loader
as `weft workflow show` ([ADR 0009](../adr/0009-active-project-workflow-dispatch.md),
an internal task), and the e2e suites no longer inject the workflow by SQL.

An unresolvable binding is a **hard error**, not a warning. The reporter
argued for a warning because plugins are swappable and a workflow may
legitimately target one that is not installed; that concern is real, and the
operator ruled that it be *expressed* rather than inferred from silence
(KB `838b4b73`): a binding may carry
`allow_unresolved: "<nonblank reason>"`. The opt-out is per binding, not per
file (a file-level opt-out would silently cover bindings added later), and it
**tolerates absence rather than skipping the check** — membership is tested
first; a resolved name is silent, an unresolved name with a reason warns on
stderr, an unresolved name without one fails. That ordering is what lets one
workflow file be correct under two plugin configurations: the stock
`software-engineering.yaml` carries reasoned opt-outs on `design_review` and
`code_review`, which are silent under a review provider that declares them and
warn under the bundled plugin alone, which declares neither.

Why a warning was the wrong instrument: the repository's own standing rule is
that a remedy which needs remembering is a discipline, not a mechanism, and
the validator already contained a warn-and-continue for a neighbouring
condition (`slog.Warn` on missing `dimensions`), which is part of why this
class persisted. That warning was removed in the same change; `dimensions:
{}` is a legitimate name-only declaration and the transition runner never
scored dimensions.

The four-arm probe that established the defect — invented name, real name,
invented name with a body, and an **orphan state** — is the shape to reuse. The
orphan-state arm is load-bearing: it fails with its own message on every
binary, which is the only way to tell "the validator accepted this" from "the
validator never ran". The coordinator's first probe failed all arms identically
because the YAML used maps where the schema wants lists; the control is what
separated a finding from a self-inflicted schema error.

## Declaring worker input compatibility

A third-party plugin serving the `gates` component declares input compatibility
on each of its `bundle.gates` entries in `plugin.yaml` or `plugin.json`:

```yaml
bundle:
  gates:
    - name: inspect_document
      type: deterministic
      worker_context:
        supported: false
        reason: "requires caller-supplied document sections"
    - name: inspect_workspace
      type: deterministic
      worker_context:
        supported: true
```

`supported` must be an explicit boolean. A false value requires a nonblank
`reason`; null, incomplete or malformed declarations are refused. This declares
compatibility with the standard `WorkflowGateInput` shape, not that a handler is
available or that its evaluation will pass. Catalog documentation and the bundled
manifest are generated from the same per-gate declaration.

A catalog owner can declare `supported: false` with a reason and
`binding_validation: true`. Its bare binding still fails. For a configured
occurrence the selected owner must affirm `gates.validate_binding` at local
dispatch, worker load and typed evaluation, including replay. Static membership
checks never call it. Core carries extra binding members as opaque JSON.
Only the selected index, edge, gate and options enter the evaluation input
and its hash. Checkpoints preserve the original ordered sequence for recovery.
Missing opt-in or a failed validation cannot be waived.

For bindings without options, omitting `worker_context` has a defined legacy behavior: input compatibility is
unspecified, so this check makes no early compatibility refusal. The ordinary
evidence validators, handler errors and fail-closed runtime policy still apply.
Omission is never converted into `supported: true` and never causes fallback to
another provider. Plugin authors should declare a disposition for every entry;
the bundled catalog requires this exhaustively. A name absent from the inventory
still follows the separate `allow_unresolved` membership rule above.

Compatibility comes from the evaluator selected by the worker's existing route
precedence. A losing provider's same-name declaration cannot veto a selected
local or review evaluator; review type-only declarations carry no such promise.
Only bindings selected for the current worker start, target, mode and range are
checked. A definition containing an incompatible binding on another transition
can still load and run. Non-worker transition callers can supply complete evidence
through the existing transition or direct gate protocol.

Known selected incompatibility refuses execution load before engine work, naming
the gate, transition edge, provider source, catalog reason and remedy: move the
binding off the worker path or supply the required evidence through a non-worker
caller. Neither `allow_unresolved` nor `on_unavailable` waives it. Provider-selected
artifact continuations are checked when their route becomes known, before the
next dependent stage; initial preflight does not predict future hook outcomes.
Typed worker-input adapter calls, including remaining-gate checkpoint recovery,
also refuse with `worker_context_unsupported`, an input error outside the
unavailability classifier. Core embedders must inject `GateContextValidator`
explicitly to enforce execution-load checks through their own runner composition.

## Running a gate without a task: `weft gate run`

Before AE the only way to pull a gate was through an SDLC task in the right
state, which made gates untestable and locked every list-shaped domain out of
the machinery. `weft gate run <name> --evidence '<json>'` (or
`--evidence-file`) is a host command (`internal/cli/gate.go`, no plugin
imports) that drives the plugin's existing `gates.evaluate` for catalog gates
and, under `--surface review`, `review.evaluate` for provider gates. Supply the
[routed review request fields](gate-route-envelope.md), with evidence under
`project_data`. The positional binding supplies `gate_name`. Supply
`review_kind` when the selected provider declares a kind for that type. Host in-process
gates are not drivable and the help says so.

Design decisions that matter to an author:

- **Evidence is documented pass-through with plugin-side validation**, not a
  host-maintained per-gate schema — the host never learns gate names or
  fields. What each gate expects is plugin data (`gatecatalog.Entry.EvidenceHelp`),
  generated into `bundle.gates[].evidence_help` and rendered in `--help`.
- **A pass requires an explicit boolean `passed` from the provider.** The
  command never touches the worker's gate runner, so it cannot report a pass
  that came from a pass-through runner or an absent provider.
- A declared delegated gate receives the ordinary request frame. The provider
  can authenticate it through its own session.
- **Applicability is explicit.** A catalog result with `not_applicable: true`
  requires `passed: false`, a nonblank reason, and an empty `violations` array.
  The standalone command exits zero with `status: not_applicable` and code
  `GATE_NOT_APPLICABLE`. A workflow acknowledges the `not_applicable` audit with
  `policy_action: continue` before advancing. This outcome supplies no pass
  evidence. Synchronous transition responses retain the aggregate `passed`
  decision and list any skips in `not_applicable_gates`.
- A catalog result can carry `violation_annotations` as an optional array of
  opaque objects or null entries aligned with `violations`. The worker delivers
  those objects to the owning retry policy without interpreting action classes.
- **The exit contract distinguishes pass, fail-with-findings, gate-not-found,
  malformed-evidence, plugin-unavailable, cannot-be-driven, gate-error and
  invalid-invocation**, and error envelopes use the canonical
  `transport.ProtocolError` body. The contract is pinned, code by code, in
  `test/e2e/runtime/gate_test.go`; read that, not a table here. Exit 5
  (`PLUGIN_UNAVAILABLE`) preserves recorded stdio startup failures in
  `error.message`, naming every failed plugin and its cause. Its
  `error.details.reason` is `handshake_deadline` if any recorded cause is a
  handshake/startup timeout, otherwise `activation_failure`. Missing
  project/config and generic no-provider errors without recorded failures
  remain `startup_failure`; the no-provider text is unchanged. Storage
  refusal still fails closed, and evaluation reasons are unchanged.
- No task and no SDLC store are created: after a run in a fresh project,
  `.weft/sdlc.db` does not exist. Exit 5 with `reason: provider_unavailable`
  carries guidance on both surfaces and is a lease-less refusal that writes no
  `task_progress` or decision-history rows
  (`test/e2e/runtime/af_lease_less_refusal_test.go`, ADR 0012).
- The per-gate evidence text in `--help` is plugin data, and the e2e derives its
  expectations from the generated manifest. Do not hand-copy those sentences into
  a test.
- weft-local's `script_runner` accepts `script_path` and optional literal `args`
  on a binding. It rejects `protocol` and other unknown fields. Validation
  checks executable access without launching the script. Launch repeats the
  check and passes the admitted root as `WEFT_GATE_WORKSPACE`.
  `script_runner` needs `WEFT_GATE_SCRIPT_ROOT`, which is in
  `internal/plugin.PluginEnvAllowlist`; before it was added the gate was disabled
  everywhere under enforce mode. Every path component from that root down to the
  script must be a non-symlink owned by the running user or root and not group-
  or world-writable, or the gate refuses it. This includes in-root symlinks and a
  group-writable tree (umask 002); the refusal names the component and its mode. The path is then executed by path, so a process running as the same
  user (or root) can still swap a component between the check and exec; that
  actor can already edit the script, and the gate does not defend against it.

Two things it does not establish: a runnable gate is not a domain-neutral work
unit (lightweight non-task items remain open), and it still needs an
initialized project and normal plugin startup.

## How gates on one transition compose

Gate bindings on an edge compose by conjunction in YAML order.
`transition.Run` evaluates all bindings matching the source and destination.
On a full run, the worker's automatic step out of a non-work state evaluates
every matching `auto: true` binding in that order. Each receives its own
options and produces its own audit record. An ordinary rejection still lets
later checks report findings. The edge advances only if every binding permits
it. A later approval cannot reverse a rejection.

For example, if the first evaluator is unavailable and its policy allows
continuation, the worker still calls the second. If the second rejects,
the worker follows the rejection policy with that gate's findings. The
waiver supplies no evaluated pass. Terminal errors and escalations stop
dispatch. Range runs respect the selected boundary and can rewind on the
first rejection. Work-stage checks retain their own retry loop.

## Runtime: what happens when the judge does not answer

A stochastic gate's judge can be unreachable. Before AE that condition was
either indistinguishable from a rejection or — on the one path where the
bundled plugin invokes a judge from a gate, `acceptance_check`'s stochastic
verifier — hard-coded to pass with an INFO finding. Both are the silent quality
loss the reporter warned about.

Each gate binding declares its own policy.

<!-- weft:generated id=gate-policy-runtime -->
`on_unavailable` accepts exactly `escalate | fail | pass | allow_if_unresolved`; absent means `escalate`.
<!-- /weft:generated id=gate-policy-runtime -->

Tests cover both an omitted key in YAML and a zero-value binding. Explicitly
setting the default would miss the path an author takes by omitting the key.
"Unavailable" is decided by one neutral classifier in
`core/gate.ClassifyEvaluationError`, enumerated from the transports' actual
failure modes (dial and read failures, deadlines, stdio crash and handshake
EOF, no active provider, provider internal errors and 5xx-class responses);
what is *not* unavailable — parent cancellation, ordinary 4xx-class refusals,
unknown method, malformed evidence/result, version mismatch, anything unrecognised
— fails closed. The catalog client specifically maps unknown gate names to
`provider_unavailable`, retaining the provider, gate, available names and original
protocol error; `weft gate run` still reports gate-not-found (exit 3). Host-only artefacts such as HTTP status codes are
translated into the neutral classes in `internal/plugin`, so core learns no
endpoint, model, prompt or credential.

`core/gate.ClassifyUnavailability` first uses that unchanged eligibility/reason
classifier, then classifies inventory membership: `unresolved` means neither the
active gates owner's catalog nor the selected review owner's claims declares the
name; `unavailable` means either declares it. A failed undeclared-name fallback
(route 4 of ADR 0010) remains unresolved even when a review provider was contacted.
A declared missing handler remains unavailable; declaration is not callability.
The adapter supplies a snapshot before routing. Missing or unknown annotations
without inventory facts conservatively mean unavailable.

`allow_if_unresolved` resolves to `pass` only for unresolved, otherwise `escalate`.
The stock design_review and code_review bindings use it; legacy pass/fail/escalate
remain reason-agnostic. No shipped workflow under `sdlc-contract/workflows/` may carry
`on_unavailable: pass`; `TestStockReasonScopedReviewBindings` and
`TestWorkflowGateBindingsResolve` (every shipped binding resolves against the
registered names) pin that. `allow_unresolved` remains authoring-time-only.
Both runners use `core/executor.ResolveUnavailableDisposition`, which delegates to
`core/gate.ClassifyUnavailability` and `ResolveUnavailablePolicy`, and share the
record-filling method. RunnerRuntime's lease binds no edge, so its explicit absent
policy resolves to the default. It records one evaluation for the bound name set,
then escalates without first failing or cleaning the workspace. Missing or failed
audit delivery returns `GateEvaluationRecoveryError`, preserving the workspace
and checkpoint. Both worker and scheduler backends supply the recorder; the
scheduler delegates through `scheduler.LocalTaskSource`. See the amendment in
[ADR 0012](../adr/0012-runner-runtime-unavailable-policy.md). Reason-scoped binding
semantics remain [ADR 0011](../adr/0011-reason-scoped-on-unavailable.md).

Package boundaries in `core` that keep this one decision: `core/gate` owns the
vocabulary and is the only place an `on_unavailable` token becomes an action;
`core/worker` and `core/executor` call `ResolveUnavailablePolicy` and never switch
on the token. `core/process` imports `core/gate` for the `allow_if_unresolved`
constant (`AcceptedOnUnavailable()` is what the doc generator reads), and
`core/gate` must never import `core/process`. `GateBinding.AllowUnresolved` and
`OnUnavailable` are strict `yaml.Node` parses (a nonblank reason string; one
accepted token). `GateEvaluationRecord.MarkUnavailable` and `MarkError` shape the
unavailable and ineligible-error rows for both runners. The old
`Fail` + `Escalate(GATE_ERROR/GATE_TIMEOUT)` pair is gone; do not reintroduce it.

The canonical audit fields and outcome vocabulary live in
[`GateEvaluationRecord`](../../core/executor/gate_evaluation.go). The outcome
says what happened; the policy action says what was done about it. Ineligible
evaluation errors are recorded before the existing failure, without escalation.
WorkflowRunner requires acknowledged recording for every outcome. A missing
recorder or failed write stops progression with audit recovery, preserving the
last acknowledged task status and claim, workspace and existing checkpoint.
RunnerRuntime requires the same acknowledgment for unavailable/error outcomes
and one aggregate passed/rejected verdict per nonempty attempted gate set, as
specified by ADR 0012's aggregate-verdict amendment. An empty roster evaluates
nothing and writes no verdict row. Aggregate names do not prove every member ran.
A policy pass still has outcome unavailable and Passed=false. If
"judge said no" and "judge did not answer" produced the same stored disposition
the feature would not exist. The record is plugin-owned; the escalation row in
the core-owned daemon store carries the same keys in its metadata (no DDL there;
`lint-table-ownership` keeps the plugin out of core tables) and a
question that says why the workflow paused.

The neutral `EscalationPolicy` was deliberately **not** reused as the trigger:
it fires on repeated genuine rejections (attempt count), and conflating that
with unreachability would retry a dead endpoint N times before escalating. Its
capability-aware vocabulary is the right thing to reuse; its trigger is not.

## Runtime: the worker has to activate the provider it routes to

The worker always uses the plugin gate-runner adapter. It runs registered local
gates first, then declared names on the active review owner, then catalog names
on the active gates owner. Otherwise it forwards unchanged to an active review
provider, or returns typed `provider_unavailable` when neither route can serve
the name. `ComponentRouter.OwnerDeclaresGate` is shared with the CLI's automatic
surface selection, using the existing review declaration reader. Catalog requests
and result validation use `internal/plugin/gates_evaluate.go`; evidence comes
from marshaling the worker's `WorkflowGateInput` with its existing JSON tags.
Each route is logged. Failures follow the [binding policy](#runtime-what-happens-when-the-judge-does-not-answer).
Malformed evidence or results remain hard errors. Two defects previously
hid behind provider activation:

1. **`weft worker` never reconciled plugin ownership.** `loadWorkerPlugins`
   activated only the `daemon` owner (and the `gates` owner) by hand, leaving
   the ownership map empty; the component router refuses to route to an owner
   that is not active. So worker mode had no review provider even with a review
   plugin installed, and gate bindings were silently skipped — the
   capstone's merge-base arm records `expected 1 gate_evaluation audit row,
   got 0`. The scheduler path had already been migrated to
   `PluginManager.Reconcile`; the worker path had not. AE mirrored it, and the
   worker now activates the reconciled owner of every component it needs.
2. **The no-provider pass-through is retired and the catalog route is built.**
   Bundled-only workers evaluate verification and acceptance_check through
   weft-local's active `gates` component. The stock unavailable opt-outs are
   exactly design_review and code_review, with per-binding reasons. Unserved
   names record `outcome=unavailable`, `unavailable_reason=provider_unavailable`
   and the policy action. Custom bindings that omit the key use the
   [default policy](#runtime-what-happens-when-the-judge-does-not-answer).
   `allow_unresolved` remains an independent authoring-time waiver. This follows
   an internal task and ruling `f08596d8` refining `c04c9e78`;
   [ADR 0010](../adr/0010-worker-no-provider-fails-closed-per-binding.md) records
   routing order, install shapes, measured fixture limits and failure classes.

Review ownership now uses the `declared_gate_types` rule: among equal-source-rank
candidates, the larger declared gate vocabulary wins, then name breaks equal
counts. Ranking shares the static inventory's component-local reader
(`handles_gate_types`, else legacy `config.types`); source rank remains first.
An activated selected review owner declaring zero types produces a typed hard
boot error naming the plugin, `handles_gate_types`, and the `plugins_disabled`
remedy. CLI/MCP app boot, worker boot, and scheduler boot refuse on this error;
`weft gate run` reports exit 5 with reason `startup_failure`. No review declarer
remains the separate no-provider case above. This implements KB `502c8f36`
and an internal task; [ADR 0008](../adr/0008-review-owner-ranks-by-declared-gate-types.md)
records the affected install shapes and the declaration-versus-callability limit.

### Gates that opt in to delegated authentication

A stdio provider uses `delegated_gate_methods` to opt in for exact gate names
under a component method. The host attaches the bearer when a held pool lease
supplies one. A pool invocation without live authority returns the hard gate
error `worker_session_unavailable`. Ad hoc runs, host transition gate calls
and `weft gate run` send ordinary frames. The provider authenticates through
its own session in session mode and requires a valid bearer in worker mode.
Provider activation, gate inventory and unavailable policy still follow the
normal binding rules.
See [delegated gate requests](../plugins/environment-and-transport.md#delegated-gate-requests).

## A gate cannot refuse before the engine runs

A gate evaluates a transition, and the first transition a run reaches comes after
its first engine execution. The only check before that execution is the worker's
run preflight (`core/worker/run_once_preflight.go`), which reports a closed set of
evidence-compatibility reasons and takes no plugin-defined refusal. The foreground
readiness probe is earlier still, and it answers one question: whether the engine
CLI is logged in.

So a prerequisite a plugin can evaluate (a declared tool is missing, a pinned
toolchain cannot be obtained) is refused at the gate, after one engine execution
has been spent. Design for that: make the prerequisite check the first thing the
gate does, before it runs any declared command; give it a typed reason that names
the missing item; and make sure the gate cannot pass and the result cannot land.
Do not put the check in dispatch or the worker to save the engine run. That would
give core knowledge of a plugin's domain, and a generic pre-run hook for plugins
does not exist.

## Managed completion evidence

Before a full managed run of a workflow with gate bindings can complete, at
least one gate must produce an evaluated pass acknowledged by the run's audit
sink. A pass from an earlier stage counts. Gate bindings continue to govern
each edge. A `not_applicable` verdict and an `on_unavailable` policy pass
permit continuation and supply no completion evidence.

A provider can mark an approval with `evaluation_skipped: true` when it
permits advancement without inspecting its subject. Audit records of
approvals expose `evaluated_pass` to distinguish evidence from permission.
When a run reaches completion with zero evaluated passes, the worker
escalates once with `NO_EVALUATED_GATE_PASS`. The active provider can supply
the question. The bundled local plugin points to `verification.commands` and
the “Declare a repository verification command” example in the topic served by
`weft docs get --topic first-use-recipes`.

A workflow with no bindings may complete without gate evidence. Standalone
gate invocations and certified stage-range handoffs keep their existing
contracts.

The selected gates determine what production evidence is required. Weft-local
validates evidence for a fresh managed attempt in addition to the gates'
ordinary checks. Its generated schema, limits and submission example are in
[Managed Completion Evidence in weft-local](../../plugins/weft-local/docs/managed-completion-evidence.md).

The host supplies neutral `workspace_managed` and `workspace_snapshot` facts in
`WorkflowGateInput`. The snapshot contains `managed`, `dirty` and `result_ref`;
the latter contains `repository_common_dir`, full `branch`, `base_commit` and
`head_commit`. The base is pinned at acquisition. The host validates the head,
branch and ancestry, so a change means a nonempty commit interval, including an
empty commit or a later-reverted sequence. This is evidence of commits, not a
claim of useful work. Uncommitted changes cannot be waived by a declaration.
A known managed producer missing its snapshot stops in recovery before evaluating
a gate; it cannot silently become a non-managed call.

The gate snapshot supplies the base and head for inspecting a result. Durable
replay and terminal delivery use their own records.

## Go test evidence in weft-local acceptance

The worker supplies the task's acceptance text. For a direct check supply
`acceptance` and an admitted `root`. Use only trusted repositories. Binding
`acceptance_check` can execute repository tests as the gate user, including
on an edge without verification. The stock software engineering workflow runs
verification first. Acceptance runs its own selected Go tests so a passing
build or an unrelated package cannot stand in for a missing test.

Name local packages explicitly, for example
`go test -count=1 -run '^TestAnswer$' ./calc/...`. A literal top-level
test name in prose also requires an observed pass. Without package selectors
a bare name searches local Go workspace modules. Prefer explicit selectors to
keep the run small. The gate serializes execution, disables result caching
and uses offline module resolution. Make dependencies available ahead of time.
It accepts verbose output, count one, package and test parallelism one and
a single literal test filter. More complex flags and shell expressions are
unsupported. The gate does not invoke the project's verification wrapper.

The reason distinguishes unsupported commands from evaluated checks.
With both path references and tests, a path overlap and passing checks are
required. For valid no-change evidence the diff check drops out and named
tests still apply. An evaluated pass covers only the checks reported.

## Documentation: one source, generated into most places

`gendocregions` derives the managed evidence region in the weft-local topic from
`gatecatalog.ProductionEvidenceGates`, `NoChangeFields`, `NoChangeCheckFields`
and the runtime no-change constants. Neutral envelope keys come from the producer
types' JSON tags. Generation fails if extraction is empty or degenerate.

The worker supplies context rather than a gate-specific document or command.
[`WorkflowGateInput`](../../core/worker/workflow_gate_input.go) owns the wire
field vocabulary; the plugin's
[`decodeWorkflowGateEvidence`](../../plugins/weft-local/pluginserver/gate_evidence.go)
derives its accepted context keys from that type. This avoids a catalog-specific
projection in the neutral worker and prevents a second handwritten field list
from drifting. Per-gate semantic preconditions remain visible in the generated
catalog help below: accepting context cannot manufacture missing evidence.

Documentation verification must follow the work's workspace to avoid certifying
an unrelated checkout. Its root admission shares the
[review-root allowlist](code-review-root-allowlist.md); selecting a root also
selects the generators that can execute there.

The gate inventory, each gate's evidence contract and the script-output
contract are derivable facts, so they are generated, never hand-copied:
`gatecatalog.Entries` (names, purpose, `EvidenceHelp`) and
`gatecatalog.ScriptOutputContract` feed the plugin manifest's `bundle.gates`
(`plugins/weft-local/internal/tools/gengateinventory`), the generated regions in the overview,
gate-authoring and skill documents (`plugins/weft-local/internal/tools/gendocregions`, registered in
`.weft/doc-generators.yaml`), the `weft gate run --help` text, and the
`script_output_invalid` error message itself — so an upgrading author hits the
migration note where the failure happens. `make generate` syncs the regions;
`make check` runs `verify-doc-regions` and `verify-generated`, whose region coverage
is derived directly from `.weft/doc-generators.yaml`. The regions were not guarded before AE:
two drifted in the release's own first PR and merged green, which is why the
guard was wired in the same release that generated the overview.

The shipped example (`examples/weft-example/workflows/example.yaml`) binds an
invented gate by design — its asset-only manifest ships no gate implementation
— and says so in the file, carrying an `allow_unresolved` reason. It is the
fixture for the authoring arms of the capstone verbatim; the run arm uses a
catalog gate because there is nothing in the example to run.


### What adding a `gatecatalog.Entries` element actually costs

The heading above says *most* places deliberately. Generation covers the manifest, the doc regions,
the `--help` text and the error message — but a new entry also has non-generated consumers, and one of
them is unreachable by the obvious search.

| consumer | kind | what it needs |
|---|---|---|
| `plugin.yaml` `bundle.gates` | generated | `make generate`, then restage the bundled package |
| overview / gate-authoring / skill doc regions | generated | `make generate` |
| `weft gate run --help`, `script_output_invalid` text | generated | nothing extra |
| `pluginserver/bridge_gate_registry.go` | hand-written | a **runnable handler** bound to the name |
| `pluginserver/gate_evidence_test.go` | hand-written | the entry must satisfy the evidence contract; the test iterates **every** entry and already carries a per-entry exception, so an entry may define its own envelope instead of `{}` |
| `internal/runtimeinit/workflow_gate_resolution_test.go` | hand-written | unions registry and catalog names |
| `gengateinventory/main_test.go` | hand-written | asserts `len(Bundle.Gates) == len(Entries)` |
| `test/e2e/capstones/ae_capstone_test.go` | hand-written | a **string constant naming the whole inventory** |

⛔ **The last row is the one that bites, and it is invisible to the search you would run.**
`grep -R -n --include='*.go' gatecatalog test/e2e` finds **no matches** — that file references the package by no symbol at
all, because it duplicates the *data* rather than importing the *package*. `verify-generated` cannot
see it either: a Go constant is not a registered generated output (a doc-region target in `.weft/doc-generators.yaml` or a whole-file `GENERATED_OUTPUTS` registration). And it cannot be derived, which is
*why* the copy exists — `test/e2e` lives outside `plugins/weft-local/`, so Go's internal-package rule
forbids it importing `gatecatalog`, the mechanism every generated consumer uses.

It is nonetheless a sound guard rather than debt: it compares against the **live** inventory scraped
from the validator, so it fails loudly on any catalog change and cannot pass while stale. Update the
constant. Do not delete the pin or loosen the assertion to clear a red — that removes a working guard
to avoid a one-line edit.

⭐ The transferable rule: **a duplicated value is invisible to a reference grep.** When enumerating
who depends on a piece of data, grep for the *values*, not only the symbol — and ask *who cannot
import this?*, because an import boundary is precisely what forces a copy.

## Still open

A failed plugin during an otherwise successful boot remains log-only when
another plugin serves storage. The startup aggregate annotates only the existing
storage-provider refusal; it neither rejects healthy-storage boots nor adds
structured diagnostics for failed losing providers. Review ownership by declared
capability (an internal task) is resolved by `declared_gate_types` and the
hard empty-owner boot diagnostic in [ADR 0008](../adr/0008-review-owner-ranks-by-declared-gate-types.md).

Worker catalog routing is resolved in
[ADR 0010](../adr/0010-worker-no-provider-fails-closed-per-binding.md); another
provider's handler behavior and callability of every declared catalog name remain unproven
by the bundled verification/acceptance fixture.

The AF fixes on these surfaces are verified end-to-end by `TestAFCapstone` in
`test/e2e/capstones/af_capstone_test.go`, using one assembled binary and a positive control
via `WEFT_CAPSTONE_BINARY` on the pre-AF merge-base. Subtest B covers ADR 0008, C
covers ADR 0009, A covers ADR 0010, A2 covers ADR 0011, D covers ADR 0012 as a
reachability sentinel only, and E covers the PR #1142 workspace contract.
RunnerRuntime's unavailable disposition remains pinned at the `core/executor`
unit seam because no dispatch surface populates a gate contract for a lease
without a workflow.

- The transitional reason-agnostic `on_unavailable: pass` form of the two stock
  review opt-outs (`design_review` and `code_review`) was replaced by
  `allow_if_unresolved` in an internal task (KB `11b8580b`);
  see [ADR 0011](../adr/0011-reason-scoped-on-unavailable.md).
- Lightweight non-task work items — a runnable gate is not a domain-neutral
  work unit.

## Related

- [ADR 0003](../adr/0003-retire-pattern-transport.md) (declaration ≠ callable handler),
  [ADR 0004](../adr/0004-gate-configuration-contract.md) (gate configuration contract per field and tier).
- [transition-gate.md](../transition-gate.md) — the synchronous runner every
  state flip calls; `ErrGateNotFound` there is the runtime half of the
  authoring-time check above.
- [../../sdlc-contract/docs/release-deploy-ceremony.md](../../sdlc-contract/docs/release-deploy-ceremony.md)
  — the `release_shipped` gate.
- `weft docs get --topic gate-authoring` / `platform-overview` — the generated
  inventory and evidence contracts as the running binary knows them.
