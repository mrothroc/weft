# Spike: project gate bindings on release transitions

Status: spike report for an operator decision. No production code accompanies it.

All code references are to commit `3b4399b1e80957e1e9ef8313c132804e9ca23f1a`.
Each claim is marked **observed** (read or run at that commit) or **inferred**.

## Question

Should a project be able to add gate bindings to release edges, next to
`release_shipped`, so that a deploy-time check no longer needs its own mechanism?

## Recommendation

**Pivot.** Build additive project deploy checks on `in_progress -> deployed`.
Do not make the release lifecycle definition replaceable, do not split
`release_shipped`, and do not route reviewer scripts through a binding.

Three findings drive this:

1. The release edge already runs every binding on it, in YAML order, as a
   conjunction. The missing pieces are the definition source, the handler map,
   the evidence shape and the audit record, not the runner.
2. The per-binding options, the `on_unavailable` policy and the per-binding
   audit record belong to the worker's runner. The synchronous transition
   runner has none of them, so there is no task-binding machinery to reuse on
   this edge. It has to be built for it.
3. A reviewer script at deploy is already expressible. `weft-review.yaml`
   accepts a `command` reviewer that runs under the same script confinement and
   stores evidence the deploy gate verifies. A binding would be a second, weaker
   route to the same outcome.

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
| First increment: extra bindings on `in_progress -> deployed` only, without splitting | Agreed in scope, with the changes below. |

**Observed** in the paid plugin's repository on the report date: it embeds a
generated copy of the same lifecycle file and calls `transition.Run` with its
own handler map. Nothing below requires it to change.

## Proposed shape

A tracked project file, read at the deploy commit, lists extra bindings for the
deploy edge. The file name is a design choice. A separate file is the safer
home: the `weft-review.yaml` parser is closed (`reviewchain.ParsePolicy`), and
every recorded attempt is bound to that policy's digest (rule 8), so extending
that file risks invalidating recorded review attempts (**inferred**).

```yaml
version: 1
gate_bindings:
  - transition: {from: in_progress, to: deployed}
    gate: script_runner
    script_path: checks/deploy-receipt
    args: ["--require", "check-full"]
```

The effective edge is then `release_shipped` followed by the project's
bindings, as in the probe.

Rules for the file:

- **Additive only.** It has no states, transitions or base bindings, so it
  cannot express removing `release_shipped`. A file that names
  `release_shipped` or `plan_review`, any other edge, or any other top-level
  key is invalid, and an invalid file refuses the deploy.
- **Unknown gate.** A name outside the set of gates that declare support for
  this edge refuses the deploy and names the gate and the allowed set. There is
  no `allow_unresolved` here: a deploy check that silently does not run is the
  failure this feature exists to prevent.
- **Unavailable.** A synchronous edge has no run to park. A script that cannot
  be launched, times out or prints invalid output refuses the deploy. Only an
  absent `on_unavailable` or `escalate` is accepted, and both mean refuse.
- **Force and bypass.** The existing bypass covers the review check only. It
  does not skip project bindings. Whether they get their own audited bypass is
  an operator decision for the design.

Design risks found:

- **Time under the write transaction.** On the atomic path the gates run
  inside the store transaction. A script that runs for minutes would hold the
  write lock. Project bindings should run before the transaction, bound to the
  deploy commit, with the existing HEAD recheck (rule 18) covering the gap.
  This also means a binding verifies a receipt; it does not run a long build.
- **No audit home.** Release transitions write no gate-evaluation record
  (`docs/transition-gate.md`). Each project binding needs a stored result:
  release, deploy commit, file digest, binding index, gate, outcome and
  findings, written with the status change.
- **Two write paths.** A release with no attempt rows is not written
  atomically. Project bindings should not be added to that path as it stands.

## Migration impact

- **Existing releases.** None without a project file: the effective edge is
  the shipped one. A project that adds the file gets the new check on its next
  deploy attempt. Deployed releases are never evaluated again.
- **Stored release review evidence.** Untouched. `release_shipped` keeps its
  name, inputs and result, and the review policy file and its digest do not
  change. Single-row verdicts stay historical, as today.
- **Schema.** One new table for binding results. No existing table is rebuilt.
- **weft-local.** `embeddedstorage` (transition evaluation and the atomic
  writer), a loader for the project file modelled on `reviewchain.LoadPolicy`,
  the catalog declaration and evidence decoding for `script_runner` on a
  release edge, storage for the result rows, and the `releases get` view.
- **sdlc-contract.** `workflows/release-lifecycle.yaml` does not change. The
  served topic `docs/release-deploy-ceremony.md` gains the new file.
- **core.** No change in the first increment. weft-local runs the project
  bindings itself and merges their results with `gate.RunResult.Merge`.
  Passing the binding to `transition.GateFunc` would be cleaner, but it changes
  a core contract every caller shares, the paid plugin included.
- **The paid plugin.** No change required. Offering the same file there is a
  separate release that needs its own approval.

## First increment

One release, weft-local only:

1. Load and strictly validate the tracked project file at the deploy commit.
   An invalid file, an unknown gate or a disallowed edge refuses the deploy.
2. Run `script_runner` bindings for `in_progress -> deployed` after
   `release_shipped`, before the store transaction, with the deploy root and
   commit as evidence.
3. Store one result row per binding in the transaction that changes the
   status, and show the rows in `releases get`.
4. Route every deploy through the atomic writer when a project file exists.
5. Document the file in the deploy ceremony topic and in
   `docs/transition-gate.md`.

Named tests the increment should carry: a rejecting script refuses the deploy
and leaves the release `in_progress`; an unknown gate name refuses; a file that
names `release_shipped` refuses; a release without the file deploys exactly as
before; a HEAD change between the script and the commit refuses.

Out of scope for the increment: other release edges, other gate names, a
replaceable lifecycle definition, splitting `release_shipped`, and any change
to core or to the paid plugin.

## If the operator prefers otherwise

- **Abandon** is reasonable if non-review deploy checks are not wanted. The
  reviewer case is covered today, and a project can keep its receipt rule as
  prose.
- **Proceed as first framed** (a replaceable definition, reuse of the task
  machinery) is not supported by the measurement: the machinery is not on this
  path, and a replaceable definition would let a project drop the transition
  rules the status values and stored evidence depend on.
