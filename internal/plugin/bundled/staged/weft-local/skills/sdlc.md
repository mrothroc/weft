---
name: weft-sdlc-workflow
description: >-
  Use when working with weft-local to follow the task lifecycle,
  design ceremony and provenance rule, release planning, code review,
  and knowledge-base workflow.
---

# SDLC Workflow

## Task Lifecycle

Tasks follow: `todo → claimed → in_progress → completed`. Design-required tasks go through `needs_design → design_ready → ready_for_implementation` first.

- Claim a task before working: `tasks action=claim task_id=<id> agent_id=<name>`
- Log progress within 30 minutes or the claim auto-reverts: `tasks action=log_progress task_id=<id> agent_id=<name> percentage=<0-100> notes="..."`
- Run code review before completing: `code action=review`
- Complete with a summary: `tasks action=complete task_id=<id> agent_id=<name> summary="<what was done>"`

## Plan and Code Review

weft-local review results declare `review_scope: structural`. Read
`checks_run`, `check_results`, and `limitations` alongside the scoreless
policy outcome. `APPROVED` applies to the available rules, and
`content_evaluated: false` records the limit of the review.

Starting a release runs the plan gate against current data. Deploying a
release uses the internal stored evidence from a complete, commit-bound
scoped code review. The public tool result omits the internal policy score.

## Design Enforcement

Tasks with `needs_design=true` need approval before implementation. Follow the
active review provider's procedure. When weft-local supplies review, use these steps:

1. Create design: `designs action=create task_id=<id> problem_analysis="..." proposed_solution="..." implementation_plan="..." technical_decisions="..." testing_strategy="..." risk_assessment="..."`
2. Run the structural check: `designs action=review task_id=<id>`
3. Obtain the judged review and record it (see below)

### The Structural Review Is Not the Verdict

On weft-local, `designs review` checks structure and looks for references to
matching human decisions in the task's project. It returns a revision-bound
`structural_review_id` with `status_transition: null`. Resolve findings or an
unavailable check and rerun review before attesting. New approval requires the
latest passing receipt with a completed decision check.

The judged review is yours to supply. Spawn an independent reviewer agent — not the
design's author and not the task's current claimant — or ask the human, and record that
verdict with `designs action=attest`, naming the `structural_review_id` the review
returned:

```
designs action=attest task_id=<id> structural_review_id=<review_id> reviewer_id="<independent_reviewer_id>" reviewer_kind="<agent|human>" verdict="<APPROVED|NEEDS_REVISION>" findings=[{"message": "..."}]
```

From the CLI:

```
weft designs attest --task-id <id> --structural-review-id <review_id> --reviewer-id <independent_reviewer_id> --reviewer-kind <agent|human> --verdict <APPROVED|NEEDS_REVISION>
```

Inline `findings` is a JSON array of objects:

```json
[
  {
    "message": "The retry policy is not specified for a partial write",
    "severity": "HIGH",
    "category": "correctness",
    "file": "internal/service/store.go",
    "line": 42,
    "recommendation": "State the retry and idempotency behaviour for a partial write"
  },
  {
    "message": "The rollout has no rollback step",
    "severity": "MEDIUM",
    "file": "docs/runbook.md"
  }
]
```

- `APPROVED` → the design is approved and the task moves to `ready_for_implementation`. Findings default to an empty list when none are supplied. Approval is immutable for that revision: change the design, run a new structural check and attest the new revision for another decision.
- `NEEDS_REVISION` → the task returns to `needs_design`; revise and resubmit. Nonempty findings are required.

**You are the reviewer of record.** Never submit a verdict that was not obtained. If you attest under your own identity you must yourself be independent of the design's author and the task's current claimant; attesting under another alias or switching `reviewer_kind` does not create independence. This local mechanism cannot authenticate reviewer aliases — it records the identity you declare, not proof that an independent reviewer performed the review. If independent review is unavailable, only a local operator may use the audited override documented in `weft docs get --topic design-attestation`. Approval never waives dependency checks, authorship continuity, or release prerequisites. Approvals saved before the attestation upgrade are reported as `legacy_grandfathered`; that migration accommodation covers the pinned revisions only — new designs, revised content and tasks still in the design phase need an attestation. The recorded migration rule and its limits are described under "Migration-time grandfathering" in docs/architecture/local-design-attestation.md.

For a parked design run, use the deprecated escalation aliases until
weft-local supports run answers through `weft decisions answer`. Read the question with
`weft worker escalations` in the owning project. Use
`tasks action=resolve_escalation escalation_id=<id> answer="<operator decision>"`
to record an answer and keep the task parked. Use a fresh design-required task
to restart design under the stock workflow. Carry over the reviewed artifact
reference and the operator's decision.

With another review provider installed, follow that provider's review instead.

`findings` is a JSON array; each item requires a `message` string and accepts optional
`severity` (`INFO`, `LOW`, `SUGGESTION`, `MEDIUM`, `HIGH`, `CRITICAL`), `category`,
`file`, `recommendation`, `task_id`, `source`, `action_class`, and `line` (integer).
The service accepts `SUGGESTION` on input and emits it as `LOW`.
Nonempty findings are required for `NEEDS_REVISION`. In place of inline findings you may
pass `findings_file=<path>`, a JSON array file inside the configured project root
(maximum 256 KiB); a file and nonempty inline findings are mutually exclusive.

An attestation outside the expected sequence is refused, and the refusal names the rule:

- **Before the structural check:** `structural_precondition_required` ("current
  structural receipt required", or "latest structural attempt must pass and be the named
  receipt"). Run `designs action=review` on the current design and attest against the
  receipt it returns.
- **On a stale receipt:** `design_revision_mismatch` ("receipt is stale; run structural
  review on the current design"). Run `designs action=review` again and attest against
  the new receipt.
- **Wrong task state:** `attestation_source_state` ("cannot attest; return to the design
  phase"). Put the task back into the design phase before attesting.
- **Self-attestation by the design's author:** `reviewer_not_design_author` ("matches
  recorded design author"). Attest with a reviewer identity distinct from the design's
  author.
- **Self-attestation by the task's claimant:** `reviewer_not_task_claimant` ("matches
  task claimant"). Attest with a reviewer identity distinct from the task's current
  claimant.
- **An already approved revision:** `approved_revision_immutable` ("approved revision
  permits only an exact retry"). No further change is needed; revise the design and
  re-review if the change is intended.

### Design Authorship

The design is a context primer. Its value is not the artifact — it is the understanding you build while writing it and defending it through review. That understanding is what makes the implementation correct, which is why weft tracks WHO WROTE a design rather than when it was attached.

**Claim the task before you design it.** `designs action=create|store` records the design's author, resolved from an explicit `agent_id` or, failing that, from the task's current claimant. If the task is unclaimed and you pass no `agent_id`, the create is REFUSED — an authorless design cannot be checked later, so it is rejected while the identity is still knowable.

**Your claim survives storing a design.** Storing a design no longer releases the task; it stays claimed by you through `design_ready` and `ready_for_implementation`, so you carry straight on into implementation. There is no re-claim step at which the task can be taken. The store operation alone does not approve anything — independent approval is what makes the task ready.

Keeping the claim while handing code writing to a spawned subagent or external executor does not preserve authorship continuity. If you delegate implementation, you delegate the primer: whoever writes the code must also claim the task, write the design, and carry it through review. Calling an executor a tool does not exempt its separate context.

**A different agent implementing your design is the thing this prevents.** When someone else claims implementation work for a design they did not write, weft compares the claimant against the recorded author. By default it records the outcome and admits the claim; deployments that opt into enforcement refuse it. If a handoff is genuine — you crashed, timed out, or were reassigned — record it as an audited waiver with `design_cleared_by` and `design_cleared_reason` naming who is taking over and why, rather than silently re-claiming.

A design whose author was never recorded (one written before authorship capture existed) is reported as UNDETERMINED and admitted, because that evidence was never captured and cannot be reconstructed. That is a migration accommodation for old work, not a way to opt out: every design created now records an author.

## Release Planning

Break work into releases with WSJF prioritization:

1. Choose the release's train before creating it: check for an existing
   `train:` label the work continues and mildly prefer reusing it; ask the
   operator when it is ambiguous (see `weft docs get --topic release-planning`
   § "Release Trains"). Then create release:
   `releases action=create project_id=<id> name="v1.0" labels="train:feature,phase:1"`
2. Create tasks assigned to the release
3. Review the plan: `releases action=review id="<release_id>" root="<absolute-checkout-path>"`.
   For a full review with a provider that requires a checkout, use an absolute
   path within its configured `review_roots` and keep it current with its
   upstream. When weft-local serves the review, omit the `root` argument.
4. Fix blockers (CRITICAL, or HIGH security, isolation or data-loss findings on the
   user's path) and record a disposition for every other finding; stop at the review
   budget and bring a scope decision if a blocker remains
5. Mark deployed when complete, from the target checkout via the CLI (the deploy gate reads the caller's
   working directory): `weft releases update --release-id <rid> --status deployed`

## Code Review

Run before completing implementation tasks, reviewing the change's related
files together in one call, including changed callers and tests:

```
code action=review code_files="file1.go,file2.go,file1_test.go" guidance="What was implemented"
```

weft-local's review is a deterministic static check of the named files; it does
not compile, run tests or discover files you left out, so name the complete
related set yourself.

Before deploying, run one release-scoped review at the deploy commit, from a
clean checkout of the target repository:

```
code action=review project_id="<pid>" release_id="<rid>" base_ref="<commit before the first release PR>" root="<absolute checkout>" code_files="<complete related file set>" guidance="What shipped"
```

At deploy, pass `--base-ref` explicitly. Without `weft-review.yaml` a complete
static pass satisfies weft-local’s release review check. No optional release
attestation opens. To require independent review, commit a policy with static
first and require static plus `attest` or a command reviewer. Use `weft code
attest` with the returned input ID to complete a required attestation.
The gate checks the latest attempt per reviewer. Version 1 evidence is historical.
On `release_review_required`, rerun the release review. HIGH or CRITICAL from
any recorded reviewer, even an optional one, blocks deployment unless every
blocker is an eligible HIGH with an audited deferral. Link each eligible HIGH finding to an open backlog task in the same
project and outside the deploying release, name the regression test in the
task's acceptance criteria, and record the reason for deferral. See
`weft docs get --topic release-deploy-ceremony` for the transition command.

Fix non-deferrable findings, including all CRITICAL findings and HIGH findings
categorized as security, isolation, or data loss. After the fixes, commit and
re-run the complete scoped review. A newer attempt supersedes that reviewer’s evidence
even when it is incomplete. The review must cover the complete related file set.

## Knowledge Base

When blocked by ambiguity, search for prior human decisions:

```
knowledge action=search project_id="<project_id>" query="the ambiguity"
```

If no prior decision applies, file a project question with weft-local using
`weft decisions request --project-id <pid> --question "<question and recommendation>" --options '<JSON array>'`.
Supply the options in order as `{"key":"…","label":"…"}` objects with
distinct keys and descriptive labels.

Keep the `request_id` and continue unblocked work. Use
`weft decisions await --request-id <id>` or find that ID with
`weft decisions list --view requests --project-id <pid> --state all`.
A timeout leaves the request `pending`. A `cancelled` request grants no approval.
The operator answers with `weft decisions answer --request-id <id> --option <key> --decided-by human`.
Never write agent conclusions to the KB.

When `answered`, weft-local automatically records the human decision in knowledge.
Read it back with `knowledge action=get decision_id="<answer.knowledge_decision_id>"`
and cite that ID, never `results[0]`. Search can lag. Never repeat a request
because a later search came back empty. An ambiguous submission must be reconciled
before any retry using the request list. A rising search count is
not proof the record is yours.
