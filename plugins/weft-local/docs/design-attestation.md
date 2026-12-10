# Design Attestation in weft-local

Use this procedure when weft-local is the active review provider. A draft can
be created with one nonempty section. Supply all six sections before submitting
the design for structural review.

```
{{invoke "designs" "review" "task_id" "\"<task_id>\""}}
```

On weft-local, `designs review` checks structure and looks for references to
matching human decisions in the task's project. It returns the `design_revision`
it checked and a revision-bound `structural_review_id` with
`status_transition: null`. Resolve findings or an
unavailable check and rerun review before attesting. New approval requires the
latest passing receipt with a completed decision check.

The judged review is supplied by the orchestrator: spawn an independent reviewer agent —
not the design's author and not the task's current claimant — or ask the human, and
record that reviewer's verdict with `designs attest`, naming the `structural_review_id`
the review returned:

```
{{invoke "designs" "attest" "task_id" "\"<task_id>\"" "structural_review_id" "\"<review_id>\"" "reviewer_id" "\"<independent_reviewer_id>\"" "reviewer_kind" "\"<agent|human>\"" "verdict" "\"<APPROVED|NEEDS_REVISION>\""}}
```

An attestation outside the expected sequence is refused, naming the rule: before the
structural check or against a stale receipt (`design_revision_mismatch`,
`structural_precondition_required`), in the wrong task state (`attestation_source_state`),
by the author or the claimant (`reviewer_not_design_author`,
`reviewer_not_task_claimant`), or against an already approved revision
(`approved_revision_immutable`). A `NEEDS_REVISION` verdict requires nonempty findings.

You are the reviewer of record when you submit the attestation: never submit a verdict
that was not obtained. If you attest under your own identity you must yourself be
independent of the design's author and the task's current claimant; attesting under
another alias, or switching `reviewer_kind`, does not create independence, and this local
mechanism cannot authenticate reviewer aliases. The review happens in the design phase,
before implementation starts and while no completion lock is held; approval is immutable
for its revision, so a changed design needs a new structural check and a new attestation.

## Verdicts and revision

- **APPROVED** moves the task to `ready_for_implementation`.
- **NEEDS_REVISION** returns the task to `needs_design`. Read the findings,
  revise the design, obtain a fresh structural review and record a new verdict
  for the new revision.

Read back the task and design to verify the verdict and lifecycle state.

`design_revision` is the current stored revision in `designs get`, each `list`
item, `get_by_task`, design-based `status`, `update`, and `attest`. It pairs
`content_sha` with `design_updated_at`. `approval_revision` identifies the
revision named by the returned approval evidence and is `null` when no such
evidence is returned. A design edit invalidates prior approval. Check
`approval_valid` on read-back actions before relying on evidence. When
`get_by_task` or `status` returns a structural receipt, its `reviewed_revision`
identifies the revision that the check covered.

## Audited operator override

When independent review is unavailable and dispatch ownership has cleared, a
local operator can approve the stored revision with a named approver and reason.

```sh
weft designs update "$DESIGN_ID" --status approved \
  --approver "$OPERATOR_NAME" --override-reason "$REASON"
```

Read back `approval_source=operator_override` and the audit receipt. The receipt
satisfies design approval for implementation entry and task completion. Deployment
reports the exception separately and evaluates release code review independently.
The declared approver and observed OS account identify the source of the override.
If dispatch holds the task, cancel the run or let it settle and retry after
ownership is released. For recovery, follow the lock guidance in the refusal.
