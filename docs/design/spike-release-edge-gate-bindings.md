# Spike: project gate bindings on release transitions

Status: spike report for an operator decision. No production code accompanies it.

All code references are to commit `3b4399b1e80957e1e9ef8313c132804e9ca23f1a`.
Each claim is marked **observed** (read or run at that commit) or **inferred**.

## Question

Should a project be able to add gate bindings to release edges, next to
`release_shipped`, so that a deploy-time check no longer needs its own mechanism?

## Recommendation

**Proceed, as a generic extension of the declarative workflow** (option A
below): one binding-evaluation contract in `core/transition`, the release
lifecycle resolved through the workflow loader, gates declared for synchronous
edges in the catalog, and results in the gate-evaluation record. Do not split
`release_shipped`. Reviewer scripts stay in `weft-review.yaml`.

A cheaper option exists (option B, weft-local only). It is one release instead
of two, but it adds a third configuration file, a second binding evaluator and
a release-only results table, and its checks are invisible to the shipped
reconciler. The comparison is in [Options](#options).

Three findings frame both options:

1. The release edge already runs every binding on it, in YAML order, as a
   conjunction. The missing pieces are the definition source, the handler map,
   the evidence shape and the audit record, not the runner.
2. The per-binding options, the `on_unavailable` policy and the per-binding
   audit record belong to the worker's runner. The synchronous transition
   runner has none of them, so there is nothing to reuse on this edge yet.
3. A reviewer script at deploy is already expressible. `weft-review.yaml`
   accepts a `command` reviewer that runs under the same script confinement and
   stores evidence the deploy gate verifies.

What a binding adds is a home for deploy checks that are not reviews. This
repository has one: the rule that `make check-full` passed on the exact deploy
commit is prose in the maintainer guide, and nothing at the status write
verifies it.

## What the release edge does today

**Observed.** `evaluateReleaseTransition`
(`plugins/weft-local/embeddedstorage/storage_handler_releases.go`) loads the
definition, refuses an undefined transition and a bare force, builds evidence,
and calls `transition.Run` with the `releaseTransitionGates` map.
`transition.Run` (`core/transition/runner.go`) collects every binding whose
source and destination match, runs each in order, and merges the results.

Four things are fixed in code:

| Fixed point | Where | Effect |
| --- | --- | --- |
| Definition source | `cachedReleaseLifecycleDefinition`, same file | Parses the embedded `release-lifecycle` file once per process. No project file is consulted. |
| Handler map | `releaseTransitionGates`, same file | Two names: `plan_review` and `release_shipped`. Any other bound name is an error. |
| Evidence | `buildReleaseTransitionEvidence` (`storage_handler_release_transitions.go`) | One typed value per edge. Every gate on the edge receives the same `ReleaseDeployInput`. Catalog gates such as `script_runner` expect a JSON object with a `binding` member (`decodeWorkflowGateEvidence`, `plugins/weft-local/pluginserver/gate_evidence.go`). |
| Runner contract | `transition.GateFunc`, `core/transition/runner.go` | The function receives evidence only. It does not receive the binding, so options never reach a gate, `on_unavailable` is never read, and no audit record is written. |

The starting premise was that the release path holds one gate handler per
edge. More precisely, it holds one handler per gate name and one evidence value
per edge.

### Probe

A throwaway test added a second binding to the shipped definition and ran the
real runner. The test was deleted afterwards.

```yaml
gate_bindings:
  - transition: {from: in_progress, to: deployed}
    gate: release_shipped
    auto: false
  - transition: {from: in_progress, to: deployed}
    gate: script_runner
    auto: false
    script_path: checks/deploy-review
    args: ["--strict"]
    on_unavailable: escalate
```

**Observed results:**

- `process.ParseProcessYAML` and `process.ParseAndValidate` accept the file.
- `transition.BoundGates` returns `[release_shipped script_runner]`.
- The parsed binding carries `options={"args":["--strict"],"script_path":"checks/deploy-review"}`
  and `on_unavailable="escalate"`.
- With the shipped handler map, `transition.Run` returns
  `transition: gate name in binding not provided by caller: "script_runner"`.
  The handler turns that into `GATE_FAILED`, so an unknown name already refuses.
- With a stub registered under `script_runner`, both gates run, the stub's
  rejection makes the aggregate `accepted=false`, and the stub receives the
  edge's evidence value with no options.

So the sample above is valid YAML for the existing parser, and it is how a
binding beside `release_shipped` would read. It cannot run today for the four
reasons in the table.

## What `release_shipped` enforces

Classes: **binding** (an independent yes/no check), **combined** (part of one
binding that cannot be split), **shared** (evidence or an option several checks
read), **transition** (semantics of the status change, across gates).

All rows are observed. `Check` is `ReleaseShippedGate.Check` in
`plugins/weft-local/internal/gates/release_shipped.go`; "builder" is
`buildReleaseDeployEvidence` in
`plugins/weft-local/embeddedstorage/storage_handler_release_transitions.go`.

| # | Rule | Where | Class | Reason |
| --- | --- | --- | --- | --- |
| 1 | Every task is completed; cancelled tasks are not counted | builder (count), `Check` step 1 | binding | Reads only the release's tasks. |
| 2 | The `repo:` label and the caller's working directory resolve to exactly one checkout | `ResolveTargetRepo` (`gates/targetrepo.go`), `Check` step 2 | shared | Its result is the root for rules 3 and 4 and the deploy root and commit for rules 6 to 13. It refuses on its own, but nothing can run without it. |
| 3 | The checkout can be inspected and has no uncommitted files | `Check` step 2, `gitstate.Inspect` | binding | Needs only the resolved root. |
| 4 | The branch has an upstream and is neither ahead, behind nor diverged | `Check` step 2, `State.IsPushed` | binding, with 3 | One inspection serves both, and a dirty tree suppresses this report. One binding, not two. |
| 5 | Every release this one depends on reached a success terminal state; every lookup failure blocks | `releaseDependencyEvidence`, `taskpolicy.EvaluateReleaseDependencies`, `runReleaseDependencyCheck` | binding | Reads release rows and the lifecycle's terminal states. Needs the commit-time snapshot (see below). |
| 6 | A release with no per-reviewer attempt needs a review; an older single-row verdict is refused as historical | `runCodeReviewEvidenceChecks` (`gates/release_review_v2.go`), `runCodeReviewEvidenceCheckRaw` | combined | Shares the deploy commit and root with 7 to 13. |
| 7 | The review policy is loaded at the deploy commit; each required reviewer has a row | `runReleaseReviewV2Check`, `reviewchain.LoadPolicy` | combined | One policy digest binds every row. |
| 8 | Each row is finalized, in scope, and its digests match the attempt, request and policy | `validateV2Row`, `validateV2Scope`, `validateV2Verdict` | combined | Same digest and commit. |
| 9 | Every reviewer reviewed the same scope as the static reviewer | `runReleaseReviewV2Check`, `reviewer.SameReviewedScope` | combined | Compares rows with each other. |
| 10 | A rejected row refuses; every HIGH or CRITICAL finding in any row blocks; an approval never offsets another row's veto | `v2RowVerdictRefusal`, `runReleaseReviewV2Check` | combined, with transition semantics | The veto is across reviewers; its remedy (rule 15) is a transition input. |
| 11 | Each row was recorded by the active review owner | `runReleaseReviewV2Check` | combined | Reads host runtime context. |
| 12 | No reviewer is a claimant of a task in the release or uses a declared implementer model | `runReleaseReviewV2Check` | combined | Needs task claimants and the policy. |
| 13 | A review whose source fingerprint differs from the release's is a non-blocking warning | `appendSourceAdvisory` | combined | Advisory on the same evidence. |
| 14 | Bare `force` is refused on this edge | `ReleaseTransitionIntent.BareForceDeployRejected` (`internal/service/release_transition_intent.go`), called from `evaluateReleaseTransition` and `ReleaseService.Update` | transition | Decided before any gate runs, at two boundaries. |
| 15 | Audited deferrals: only eligible HIGH findings, one per finding, each with a backlog task; never combined with force or skip | `ValidateDeferralUpdate`, `checkFindingDeferrable` and `checkDeferralTask` (`gates/release_deferrals.go`), `acceptedDeferralDrafts` | transition | Caller intent that changes a refusal into a pass and writes audit rows. |
| 16 | Audited bypass of the review check with operator and reason | `v2BypassDecision`, `runCodeReviewEvidenceCheckRaw`, `auditReleaseTransitionIntent` | transition | Caller intent scoped to one check; recorded as the decision. |
| 17 | A per-reviewer pass writes exactly one decision row, and deferral audits, in the transaction that changes the status | `UpdateReleaseWithDeferrals`, `acceptedReleaseReviewDecision` (`embeddedstorage/storage_handler_release_deferrals.go`) | transition | Evidence written with the status change. |
| 18 | The checkout's HEAD is read again before commit and must equal the reviewed commit | `UpdateReleaseWithDeferrals` | transition | Snapshot consistency for the whole edge. |
| 19 | Attempt rows that appear after the path was chosen refuse the deploy | `runReleaseTransition` | transition | Guards the choice between the two write paths. |
| 20 | Tasks completed under a design override, or without verified design approval, produce warnings | builder, `Check` (final loop) | binding | Independent and advisory. |
| 21 | Warnings and information never block | `hasBlockingViolation` | combined | Aggregation inside the gate. |

### Measurement

Of 21 rules, 5 are independent checks that would make 4 bindings (1, 3 with 4,
5, 20). Nine form one review binding (6 to 13 and 21). One is shared evidence
(2). Six are transition semantics (14 to 19).

Splitting `release_shipped` would therefore produce five bindings and leave the
six transition rules where they are. No project need found in this spike
requires removing or reordering any of the five. The split buys nothing for the
first increment and puts stored review evidence at risk, so it is not
recommended.

### The paid-plugin coordinator's inputs, checked

| Input | Verdict |
| --- | --- |
| Tasks completed, clean and pushed checkout, and release dependencies could each be a binding | Confirmed (rules 1, 3 with 4, 5). Clean and pushed are one binding here. |
| CI receipts could be a binding | No such rule exists in weft-local at this commit. It is the best candidate for a project-added check. |
| An external reviewer script could be a binding | Not recommended. It exists as a `command` reviewer inside the review policy (`reviewchain.KindCommand`, `reviewchain/command.go`), where its verdict is stored, reused, checked for independence and subject to deferral. |
| Change evidence and the seams review share one commit window and can only be one binding | Confirmed for weft-local's equivalent (rules 6 to 13). |
| Repository label mapping is shared evidence, not a gate | Confirmed (rule 2). |
| Bypass, adjudication of a stored review, bare-force refusal, typed evidence written with the status change, veto and deferral are transition semantics | Confirmed (rules 10, 14 to 17). Rules 18 and 19 belong to the same class. |
| Deploy checks must read one consistent snapshot | Partly true today. `UpdateReleaseWithDeferrals` evaluates inside the store transaction. A release with no attempt rows takes `runReleaseTransition` followed by a separate `UpdateRelease`, which is not atomic. |
| Deploy checks need the caller's checkout | Confirmed. The builder calls `os.Getwd`. |
| `release_shipped` keeps its name and result; a project may add but not remove; an unknown name refuses | Agreed. The runner already refuses an unknown name. |
| First increment: extra bindings on `in_progress -> deployed` only, without splitting | Agreed as the first user-visible step, without the split. See [Options](#options) for what has to come first. |

**Observed** in the paid plugin's repository on the report date: it embeds a
generated copy of the same lifecycle file and calls `transition.Run` with its
own handler map. Nothing below requires it to change.

## Constraints either option must keep

- **Nothing long inside the write transaction.** On the atomic path the gates
  run inside the store transaction (`UpdateReleaseWithDeferrals`). A script
  that runs for minutes would hold the write lock. Added bindings run before
  the transaction, bound to the deploy commit.
- **Verify a receipt; do not run a build.** A status write has no worker
  budget. A deploy binding checks that a build or a CI run passed on the deploy
  commit.
- **The HEAD recheck stays** (rule 18) and covers the gap between an added
  binding and the commit.
- **One write path.** A release with no attempt rows is gated and then written
  separately. A deploy that evaluates added bindings goes through the atomic
  writer.
- **Review policy stays in `release_shipped`.** Veto, deferral and the audited
  bypass (rules 10, 15, 16) are policy over stored review evidence, which is
  why `weft-review.yaml` remains.

## Options

### Option A: generic workflow extension

**1. One binding-evaluation contract in `core/transition`.** The evaluator
receives the binding occurrence (index, gate, options, `on_unavailable`) with
the evidence, and the caller supplies an audit sink. All claims here are
observed unless marked.

- Callers of `transition.Run` in this repository: release transitions
  (`evaluateReleaseTransition`), design transitions (`designtransition.Run`,
  `plugins/weft-local/internal/designtransition`), and manual task transitions
  (`runWorkflowTransition`, `plugins/weft-local/pluginserver/bridge_workflows.go`).
  The reconciler calls only `transition.BoundGates`. The paid plugin has five
  call sites.
- The worker does not use `transition.Run`. `WorkflowRunner.automaticEdge`
  (`core/worker/workflow_automatic.go`) walks binding occurrences itself,
  passes each gate its binding through `input.forBinding`, applies
  `GateBinding.UnavailablePolicy`, and records through a lease-guarded
  `RecordGateEvaluation`. Checkpoints, disputes and range runs are woven into
  that loop.
- Cost: an additive function and types (for example `RunBindings`), with `Run`
  kept as a wrapper, is the next core version with no entry in
  `tools/wirecompat/breaks.json`, and the paid plugin's call sites keep
  compiling. Changing `GateFunc` itself is a recorded break that forces every
  caller to change at the pin bump.
- Sharing semantics with the worker does not require moving the worker's loop
  in the first release. Both paths can share the binding occurrence type, the
  unavailable-policy rule and `gate.ClassifyEvaluationError`. Converting the
  worker loop is a separate, larger refactor (**inferred** from the coupling
  above).
- A synchronous edge has no run to park, so `escalate` means refuse. Whether
  `pass` and `allow_if_unresolved` are honoured on a synchronous edge is a
  design decision; the shipped lifecycle bindings would be unaffected, since
  they are required (below).

**2. The release lifecycle resolves through the workflow loader.**

- Today `LoadProjectWorkflowFile` (`core/process/loader.go`, ADR 0009) reads
  `.weft/process.yaml`, then `.weft/workflows/default.yaml`, for the task
  workflow only. With a file present, the only selectable process is that
  file's name.
- **There is no overlay or inheritance concept to extend.** A project file is
  a whole definition that replaces the plugin's. The nearest existing ideas
  are that a tier-1 file selects gate implementations by name and may carry no
  gate body (ADR 0004), and that a binding may carry `allow_unresolved`.
  Nothing marks a binding as required, and nothing merges two definitions.
- So this part is new, and generic: a project file for a named process that
  inherits a base definition and adds bindings, and a `required` marker on a
  base binding that the resolved definition must still contain. For a fixed
  lifecycle the states and transitions must equal the base, because the
  release statuses are generated into Go
  (`release_lifecycle_generated.go`) and the plugin owns the status mapping
  (ADR 0015).
- The collision rule in ADR 0009 needs extending from one active file to one
  per named process.
- Consumers of the embedded release definition that would switch to the
  resolved one: `cachedReleaseLifecycleDefinition` (transitions and dependency
  terminals) and `releaseSnapshot` (`embeddedstorage/reconcile.go`).

**3. Catalog declarations and the gate-evaluation record.**

- A catalog entry declares worker support through `gatecatalog.Entry.WorkerContext`,
  generated into `bundle.gates`. `ValidateGateBindings` and
  `ValidateGateOccurrence` (`core/process/gate_context.go`) return without
  checking when the scope is not a worker, so synchronous edges are unchecked
  today. The generic shape adds a sibling declaration for synchronous edges and
  validates it the same way, at authoring time and at the transition.
  `script_runner` then declares release-edge support and decodes release
  evidence (deploy root and commit) beside its binding.
- `GateEvaluationRecord` (`core/executor/gate_evaluation.go`) is task-shaped:
  it carries `task_id`, `engine`, `model` and `attempt`, it is listed by
  `tasks list_gate_evaluations --task-id`, and the worker writes it under a
  lease. Reusing it for a release needs a subject reference on the record, a
  schema version, a storage migration, and care with the digest profiles its
  comments name. For a release the sink writes in the status-change
  transaction.

**4. Review policy.** Unchanged, inside `release_shipped`.

**Fit with ADR 0028 and the shipped reconciler.** Observed in
`core/reconcile` and `embeddedstorage/reconcile.go`:

- The reconciler evaluates `transition.BoundGates(def, current, firstHop)` in
  binding order and identifies each by `binding_index`. Bindings in the
  resolved release definition therefore appear in
  `weft reconcile --kind release` without a change to ADR 0028 section 1. A
  deploy script binding would declare mode `expensive` with a remedy, not
  `observe_only`.
- `releaseSnapshot` attaches declarations only for `plan_review` and
  `release_shipped`. An added binding with no declaration would be reported as
  not evaluated (**inferred** from ADR 0028 section 4; not run).
- The host recomputes the digest of `process_yaml` and parses it with
  `process.ParseAndValidate` (`core/reconcile/reconcile.go`). The design must
  therefore define the effective definition as one parseable document with
  stable bytes. Inheritance needs a deterministic renderer in `core/process`,
  shared by the loader, `weft workflow show` and the snapshot. ADR 0009 carries
  file bytes without reserialisation today, so this is a new obligation.
- ADR 0028 says a fixed entity lifecycle "comes from its owner's canonical
  definition". The record needs a note that this is the resolved definition.
  Its rule that snapshot metadata "cannot add or remove definition bindings"
  is consistent: bindings come from the definition.
- ADR 0028 forbids recording an evaluation during observation. A
  caller-supplied sink fits: the observer supplies none.

No other record on declarative workflow reconciliation was found under
`docs/adr/`.

**Cost.** Two releases, plus the paid plugin's own follow-up:

1. Core contract, record subject, and adoption by the three synchronous
   callers. Users see gate-evaluation records for release and design
   transitions. No new configuration.
2. Named-process project files with inheritance and required bindings, the
   synchronous-edge catalog declaration, `script_runner` on the release deploy
   edge, and the reconciler declaration.

It touches `core` (one version), `sdlc-contract` (the `required` markers in
`workflows/release-lifecycle.yaml`, the deploy ceremony topic), weft-local
(`embeddedstorage`, `gatecatalog`, `pluginserver`, storage), ADR 0009 and
ADR 0028 notes, and `docs/architecture/gate-authoring-surfaces.md`. Both
releases need designs.

A project would write:

```yaml
process:
  name: release-lifecycle
  extends: release-lifecycle
gate_bindings:
  - transition: {from: in_progress, to: deployed}
    gate: script_runner
    script_path: checks/deploy-receipt
    args: ["--require", "check-full"]
```

The `extends` key is illustrative; the design chooses the syntax. Removing
`release_shipped` is impossible by construction, because the base marks it
required and the file can only add. An unknown gate refuses at authoring time
through the static inventory check and again at the transition.

### Option B: weft-local only

A tracked project file, read at the deploy commit, lists extra bindings for
the deploy edge only. weft-local loads it, runs `script_runner` after
`release_shipped`, merges results with `gate.RunResult.Merge`, and stores one
row per binding in a new table written with the status change.

- **Cost.** One release. No core change, no `sdlc-contract` workflow change,
  nothing for the paid plugin.
- **What it adds that is not generic.** A third configuration file with its
  own loader beside the workflow YAML and `weft-review.yaml`; binding
  evaluation in weft-local that bypasses `core/transition`; a release-only
  results table; and an additive-only rule coded for one file.
- **Reconciler.** Its checks are invisible to `weft reconcile --kind release`,
  because the reconciler reads only the definition's bindings. Making them
  visible would need an amendment to ADR 0028.
- **One property A lacks.** The file is read at the deploy commit, as
  `weft-review.yaml` is, so the checks are tied to the reviewed tree. Project
  workflow files are read from the working tree at call time. Under option A a
  required binding still cannot be dropped, and the evaluation record can
  carry the definition digest.

### Comparison

| | A: generic | B: weft-local only |
| --- | --- | --- |
| Releases | 2, both designed | 1 |
| Core version | 1, additive | none |
| New configuration | project file for a named process, same loader | separate file and loader |
| Evaluation | one contract for all synchronous edges | second evaluator in weft-local |
| Results | gate-evaluation record with a subject | new release-only table |
| Reconciler | bindings appear; declaration added | invisible without an ADR amendment |
| Other lifecycles and manual task transitions | covered by the same contract | not covered |
| Paid plugin | optional follow-up; keeps compiling | unaffected |
| Largest risk | effective-definition bytes and digest; record schema change | a parallel path to retire later |

Option A is recommended because it answers the three questions the operator
set for this change (is it the generic workflow, does it keep concerns and
contexts separate, is it a clear extension of the declarative concept) and
option B answers none of them. Its extra cost is one release and one core
version.

## Migration impact

Common to both options:

- **Existing releases.** None without a project file: the effective edge is
  the shipped one. Deployed releases are never evaluated again.
- **Stored release review evidence.** Untouched. `release_shipped` keeps its
  name, inputs and result, and the review policy file and its digest do not
  change. Single-row verdicts stay historical, as today.

Option A adds a gate-evaluation record schema version and migration, the next
core version, and `required` markers in the shipped lifecycle file, which the
paid plugin receives when it next vendors that file. At this commit the parser
treats an unknown key on a binding as a gate option (observed in the probe), so
the marker needs a parser change in `core/process` before the file carries it,
and an older consumer would pass it to the gate as an option. Option B adds one
new table.

## First increment under option A

The first release is the contract, with no new configuration:

1. `core/transition` gains the binding-aware evaluation with a caller-supplied
   sink; `Run` remains.
2. The gate-evaluation record gains a subject.
3. Release, design and manual task transitions adopt it and write records.
   Release records are written in the status-change transaction.

Named tests: two bindings with the same gate name on one edge each receive
their own options; an unavailable evaluator on a synchronous edge refuses and
records the refusal; a release deploy writes one record per binding in the
transaction that changes the status, and a failed status write leaves none;
existing callers of `Run` behave as before.

The second release carries the project file, required bindings,
`script_runner` on the deploy edge and the reconciler declaration. Its named
tests: a rejecting script refuses the deploy and leaves the release
`in_progress`; a project file that omits a required binding or changes a state
refuses; an unknown gate refuses at authoring time and at the transition; a
release without a project file deploys exactly as before; a HEAD change
between the script and the commit refuses; `weft reconcile --kind release`
lists the added binding as not evaluated with its remedy.

## Other outcomes

- **Abandon** is reasonable if non-review deploy checks are not wanted. The
  reviewer case is covered today, and a project can keep its receipt rule as
  prose.
- **A replaceable definition without required bindings** is not supported by
  the measurement: it would let a project drop the transition rules the status
  values and stored evidence depend on.
