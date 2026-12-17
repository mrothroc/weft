# Independent design stage

The stock software-engineering workflow runs `needs_design`, then `design_ready`
with action `design_review`, then the author-continuation route
`design_resume` → `design_claimed` → `implement_design`. Ordinary `in_progress`
starts retain their existing behavior. These continuation states are runner-internal
routes, not public task statuses. Each declares `status_projection` naming its
canonical public status: readiness, claimed work, or implementation in progress.
State entry reads this declaration in the plugin; the host has no alias map.
The task get/list responses retain the canonical status throughout traversal. The reviewer stage selects
`review:design-attestation-v1` from the active daemon owner's observed capabilities.
Its `design.attest` artifact hook and the canonical approval preconditions enforce
permission to implement. Declared `design_review` gates still run with their
existing `on_unavailable` policy. Missing callable hooks fail closed.

On a fresh ad hoc dispatch, weft-local checks the current design approval
before reservation. A task in `needs_design` or `ready_for_implementation`
with valid approval starts at the `todo` execution cursor. The stored status
stays unchanged until claim. The runner follows `todo → claimed → in_progress`
and starts a fresh implementation session with the approved design in the
hydrated Quest. It skips authoring, publication and independent review.
Session affinity with the author applies within the original run only.

When an ad hoc Fail is confirmed after approval, weft-local keeps the failure
and any gate findings, clears the claim and leaves the task at
`ready_for_implementation`. Redispatch normally to implement that revision.
Escalations still require resolution. A `todo` task with design history and
no stored design is refused before reservation with a hint to use `needs_design`.

This follows [ADR 0022 §3](../adr/0022-stage-execution-settings-and-session-continuity.md)
and [ADR 0023](../adr/0023-engine-artifact-write-authority.md). A different model or
producer label does not establish independence. The human review decision permits
an orchestrator, or an agent it spawns, to review, while refusing a reviewer equal
to either the author or claimant. The host-issued restricted principal is that
spawned reviewer. It is an effect identity, with no claim of process, credential,
or filesystem isolation.

## Principal and authority

`StageHeadResolver` in `internal/daemon/runcomposition/stage_identity.go` privately
issues a fresh principal and portability scope for an independent visit. These
come from host composition, never verdict JSON, engine environment or workspace
files. The parent acquisition, claimant and lock owner remain unchanged. Before
engine effects, `WorkflowRunner.resolveStage` admits the visit through the
RunState writer, recording the principal, selected engine, independence anchor
and digest of the declared outputs and hook.

Native reviewers must report a session that matches the admission and differs
from the author's session. They can use the same engine as the author. Missing
or colliding native sessions cannot qualify through another proof.

Ad hoc dispatch also supports a different executor using the in-process
`--print` adapter after a native author. A `fresh_process` visit records the
adapter and leaves the session empty. After clean completion, the adapter
confirms one joined, drained launch with a known leader in this invocation.
The runner checks the issued head and records the observed `launch_nonce`.
It identifies the grant's process receipt in `adhoc_execution_drains`.
A verdict rewrite requires another principal and launch.

The host checks the open visit, grant, actor and artifact declaration inside
the ad hoc issuer transaction. The signed stage witness uses version 1 for a
native session and version 2 for a fresh process. Version 2 binds the adapter,
author engine and selected engine. Prepare precedes launch and carries no
nonce. Publish requires the recorded nonce. The weft-local plugin checks the
signed witness with `ValidateAdhocStageWitness` under the task fence.
Pool admission still checks the live native visit. A private proof then
admits `DesignAttestationService.attestInTransaction`; canonical author/claimant
independence and revision checks still apply transactionally. Public `designs
attest` continues to refuse locked tasks. There is no unlock, relock or reclaim.

## Read and verdict

The runner selects the latest completed source-stage publication, or its certified
imported output, and reads that exact stored revision through the original hook.
It freezes the UTF-8 content and input reference before starting the reviewer.
The reviewer receives this content and exact structural receipt as data. It emits
only the declared `.weft/artifacts/design-verdict.json` regular file, subject to
the [artifact collector's rules](stage-artifact-hooks.md).

The verdict is a strict JSON object:

```json
{
  "version": 1,
  "stored_ref": "runner-supplied-reference",
  "revision": "runner-supplied-revision",
  "structural_review_id": "runner-supplied-structural-receipt",
  "verdict": "APPROVED",
  "findings": []
}
```

`NEEDS_REVISION` requires actionable findings containing a message and severity.
Unknown fields, duplicate keys, malformed values, null findings, missing files
and a mismatched reference, revision or structural receipt fail closed. No
reviewer identity field is accepted. The hook supplies the authenticated stage
principal and reads back canonical approval and task state before acknowledging
an applied transition. The completed stage output retains the exact input revision and
the durable verdict receipt, separately from the resulting approved revision.

A storage owner whose own content review already approves can satisfy this stage
without launching a reviewer when it does not declare the independent capability.
The trusted stage planner requires the original durable approved lifecycle
acknowledgment and an exact hook read. It records a `satisfied` visit with that
receipt, without a native session or invented reviewer. A pending source receipt
cannot use this route. Selection uses capabilities and receipts, never provider
names; core interprets only opaque plans and acknowledgments.

## Revision, continuity and ranges

`NEEDS_REVISION` acknowledges the task's return to `needs_design` and supplies that
declared transition as `next_state`. The runner consumes its existing lease-wide
RevisionBudget before the author rerun. Exhaustion escalates through the same
RunFinalizer. The author anchor is `needs_design`; both its rerun and
`implement_design` use that affinity, never the previous review visit's session.
In the stock workflow, the fifth acknowledged rejection or the second
consecutive rejection with the same identified findings parks the task before
the next author visit. With weft-local, the in-run verdict finding can include
`rule_id` or `category` and a stable `target_anchor` such as an acceptance
criterion or a document section. The artifact hook forwards these identities
when feedback v2 is negotiated. Legacy feedback still counts toward the round
limit. The escalation inbox shows the reviewed design and current findings.
New content creates a new revision and requires a fresh structural receipt and
independent verdict. Earlier approval cannot authorize the replacement.

The durable evidence is `daemon.db`'s existing `run_states` record. Each engine
visit records `actor_ref`, `selected_engine`, `independent_of`,
`artifact_declaration_digest`, `mode`, `anchor` and its observed `session` or launch evidence.
`affinity_sessions["needs_design"]` remains the author's session. Completed
outputs include the exact artifact inputs and publication acknowledgment. A
capstone can assert that design and implementation sessions equal this anchor,
review principals and native sessions differ, revision returns to the same author
session, and approval precedes implementation. A `satisfied` visit has no engine
session. Interrupted open visits require inspection, not implicit replay.

Stage ranges retain `ForwardCorridor` ambiguity refusal (`RANGE_AMBIGUOUS`) and
arrival boundaries. The stock graph keeps the `claimed -> needs_design` claim-return
edge so a task claimed at the design stage can still reach `design_ready`, and the
corridor treats that declared edge as a loop rather than a second forward route. Its
design corridor is therefore unique: `needs_design..ready_for_implementation` is the
ordinary approval path and `needs_design..implement_design` is the author route
through `design_ready`, `design_resume` and `design_claimed`. Ordinary
`todo -> claimed -> in_progress` starts are unchanged. A custom graph that still
carries another forward branch into the design corridor keeps the ambiguity refusal;
the runner never silently picks a range through ambiguous paths.

## Failure and placement

Unavailable configured reviewer engines and concrete native launch failures
escalate as `STAGE_ENGINE_UNAVAILABLE`; missing authenticated principal support
uses `STAGE_IDENTITY_UNAVAILABLE`, and a reused native author session uses
`STAGE_IDENTITY_COLLISION`. Session-affinity and recovery failures retain the
existing typed reasons and inspection behavior. Ordinary engine execution errors
retain ordinary failure behavior.

Missing or empty verdict files use `ARTIFACT_MISSING` or `ARTIFACT_EMPTY`.
`ARTIFACT_VERDICT_INVALID`, `ARTIFACT_IDENTITY_MISMATCH` and
`ARTIFACT_REVISION_CONFLICT` refuse invalid content, forged actors and stale
inputs. Hook absence or incompatible extensions escalates as
`ARTIFACT_HOOK_UNAVAILABLE` or `ARTIFACT_HOOK_VERSION_UNSUPPORTED`; an unavailable
stage planner uses `ARTIFACT_STAGE_POLICY_UNAVAILABLE`. Definitive errors remain
in the single terminal run result; uncertain publication acknowledgments retain
`ArtifactRecoveryError` and require receipt inspection, with no automatic retry.

For ad hoc dispatch, weft-local marks an invalid finding severity for one
rewrite. After confirmation, the runner records the refused visit without an
artifact receipt and sends the diagnostic and prior verdict to a fresh reviewer
on the same stored input. This costs one lease rerun credit and leaves the
revision round count and previous findings unchanged. Another invalid verdict
escalates as `ARTIFACT_VERDICT_REWRITE_EXHAUSTED`. A valid verdict follows the
usual approval or revision path.

Pool placement runs the independent stage through the same path: the reviewer
principal comes from the same stage-head resolver bound to the acquisition, and the
provider admits its attestation against the run's live RunState visit and the
executing worker's claim, lock and completion lock, inside the acquisition's lease
mutation, instead of an ad hoc task guard. A provider that does not serve pool
artifact hooks keeps the legacy contract and refuses the stage as described in
[placement](stage-execution-settings.md#placement).
