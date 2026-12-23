---
name: plan-review-burndown
description: >-
  Use when running, checking, or fixing weft release plan reviews.
  Triggers on phrases like "run plan review", "check the plan",
  "review the release plan", "fix plan review findings", or after
  plan-breakdown creates a release that must pass the phase-3 plan
  gate before implementation.
---

# Plan Review Burndown

Use this skill after a release is structured and before agents are
dispatched. The goal is to meet the active plan review policy and resolve
the findings.

## Trigger Phrases

Invoke this skill for:

- "run plan review"
- "check the plan"
- "review the release plan"
- "fix plan review findings"
- "phase 3 review"
- Any handoff from `plan-breakdown`

## Run The Gate

For full plan review with an agentic provider that requires a checkout, use
an absolute path within its configured `review_roots` and keep the checkout
current with its upstream. Omit the `root` argument when weft-local serves the
review. Its structural plan review accepts the release identifier alone.

Run the release plan review:

```text
releases action=review id="<release_id>" root="<absolute-checkout-path>"
```

Use review findings as the work queue for this phase. When weft-local serves
the result, read `checks_run`, `check_results`, and `limitations`.
`APPROVED` means the available rules met the local structural policy.
Independent plan judgment remains a separate step where the project requires it.

Check the release's size and WSJF order as part of the burndown; the rules are in
`weft docs get --topic release-planning` § "Release Size".

When a finding asks you to fill or rebalance the release, compose from the top
of the WSJF ranking across the backlog and all planned releases (§ "WSJF
Prioritization"), within the size cap, rather than pulling from the next
planned release. Do not add work to an in-progress release without the
operator's approval of that specific addition (§ "Work Discovered
Mid-Release"); when your storage provider enforces it with an audited approval,
supply the approval the operator gave and never work around the refusal.

## Finding Disposition

Triage every finding:

- **CRITICAL**, and **HIGH** about security, isolation or data loss on
  the increment's real user path, block. Fix them.
- **Any other finding** — another HIGH, MEDIUM, LOW or INFO — gets a
  recorded disposition (see § Review Within the Budget): fixed, refuted
  with evidence, or deferred to a backlog task with a named test.

Do not dismiss findings silently. For every finding, run one of: a
fix command, an operator decision, or write a non-actionable rationale
into the release/task description.

Example documentation pattern:

```text
INFO finding about effort estimates accepted as known gap; release
scope is dependency-ordered and task AC is objective. (decision
recorded 2026-05-12)
```

## Fix The Plan

Valid fix commands:

- **Tighten task acceptance criteria.** Run:
  ```text
  tasks action=update id="<id>" acceptance_criteria="<new ac>"
  ```
- **Add missing dependencies.** Run:
  ```text
  tasks action=add_dep task_id="<blocked>" depends_on_task_id="<blocker>"
  ```
  Claims in `weft-local` skip dependency checks.
  Before dispatching implementation, list the blockers and verify their status
  using the `dependency-management` topic.
- **Split oversized or mixed-scope tasks.** Run `tasks action=create`
  for each split, then mark the original cancelled with a pointer.
- **Move work to the right release/epic/journey.** Run `tasks
  action=update release_id=...` etc.
- **Mark design-required tasks.** Run:
  ```text
  tasks action=update id="<id>" needs_design=true
  ```
- **Cite human decisions that constrain the plan.** Follow Operator decisions below.

Do not patch symptoms. If a finding exposes a structural planning
problem, fix the structure.

## Review Within the Budget

When the budget allows a re-review, re-run with the same provider-specific
root rules:

```text
releases action=review id="<release_id>" root="<absolute-checkout-path>"
```

**Review budget.** Each change gets one automated weft review, plus at
most one independent read. Do not run further rounds.

**What blocks.** Only CRITICAL findings, and HIGH findings about
security, isolation or data loss on the increment's real user path,
block the change. Fix those.

**Every other finding gets a recorded disposition**, never a silent
dismissal:

- fixed (with the commit or ref);
- refuted (with the evidence);
- deferred to a backlog task with a named test. Record the finding, the
  linked backlog task, the named test and the reason. Deferral is a
  normal, expected outcome.

**Stop rule.** If blocking findings remain after the budget, or the
blocking count is not falling, stop the review loop. Follow Operator decisions
for the scope decision (cut, fail closed, defer or split).

A complete release-scoped code review with NEEDS_REVISION can use audited
deferrals for eligible findings at deploy. Follow `deploy-ceremony` for the
operator's transition command and the evidence it requires.

Do not run `force=true` to bypass gate findings. Force bypass makes
the release invisible to the quality system.

## ESCALATE Is Terminal

If the disposition is ESCALATE, stop the review loop. The reviewer found
a real conflict that requires domain expertise; this is a judgment, not a
transient failure. Read `escalation.reason` and `escalation.question`,
then follow Operator decisions below to resolve the conflict.

Never re-run the gate on an unchanged plan in the hope of a different
verdict. The reviewer is stochastic, so a second opinion on identical input
is not new evidence — it is a reroll, and it launders a real block into a
pass. This is the same class of error as running `force=true` to bypass
gate findings.

Re-running the gate is correct only once the recorded human decision has
materially changed the plan. The input, not the verdict, is what you
re-submit.

An ESCALATE is not a review failure. A transport or reviewer-pipeline
failure — a timeout, a 5xx, a truncated or oversized response — never
produced a verdict at all, and is safe to retry as-is, except a refusal whose
details carry `retryable: false`, which is terminal.

**A review refusal whose details carry `retryable: false` is terminal: stop, do
not retry, split or re-run, and report to the human.** The refusal fails the same
way on every attempt, so a retry, a split batch or a re-run only adds load. Key on
the details, not on one provider's error code; a capacity refusal such as
`SERVICE_BUSY` is one example. Stop reviewing and report the error code, the
`session_id` and any `retry_after_seconds` to the human.

Record every review attempt with its outcome class: a VERDICT
(disposition APPROVED, REJECT or ESCALATE, with the review session id)
or NO VERDICT (transport: timeout, 5xx, truncated or oversized, or
empty stream, with the error). A no-verdict attempt is never recorded
or reported as a verdict, and does not count as a review; retry it
as-is. A recorded verdict is never retried as if it were transport.

## Operator decisions

If a finding requires human input, run:

```text
knowledge action=search project_id="<project_id>" query="<ambiguous scope or contested priority>"
```

If prior guidance resolves the finding, apply it and write the
citation into the task or release description.

If search returns zero, first run a known positive-control query. A zero can
mean no prior decision, overly specific terms, or projection delay; try shorter
terms or synonyms and allow time for recent writes to appear.

In Claude Code, prefix each command with `python3 -I "${CLAUDE_SKILL_DIR}/../../hooks/weft-ask.py"`.

If knowledge leaves the question open, run `ask <pid> "<question and recommendation>" "<option>" "<option>"` before asking in chat. Continue unblocked work. Run `check <pid>` when you resume work on that question.

Never answer a reminder yourself. If the operator answers another way, settle your own request by ID. Run `record <pid>`, then repeat with `--settle <id> "<operator’s exact words>"` or `--keep <id>` for each pending request. Never record that answer twice.

If the helper is unavailable before filing, use
`weft decisions request --project-id <pid> --question "<question and recommendation>" --options '<JSON array>'`.
Supply the options in order as `{"key":"…","label":"…"}` objects with
distinct keys and descriptive labels, including
`{"key":"record","label":"Other — supply a note"}` for a free-text reply.

For manual checks, keep the `request_id` and use
`weft decisions await --request-id <id> --timeout-seconds 0` or find that ID with
`weft decisions list --view requests --project-id <pid> --state all`.
A timeout leaves the request `pending`. A `cancelled` request grants no approval.
The operator answers with `weft decisions answer --request-id <id> --option <key> --decided-by human`.
Never write agent conclusions to the KB. See `weft docs get --topic agent-supervision` § "Only decisions that outlive the release belong in the knowledge base" for the record test, when to use a request, and where one-off approvals go instead.

When `answered`, weft-local automatically records the human decision in knowledge.
Read it back with `knowledge action=get decision_id="<answer.knowledge_decision_id>"`
and cite that ID, never `results[0]`. Search can lag. Never repeat a request
because a later search came back empty. An ambiguous submission must be reconciled
before any retry using the request list. A rising search count is
not proof the record is yours.

Then apply the decision to the plan and re-run plan review. Re-running is
valid here because the decision changed the plan. Re-running an unchanged
plan to clear an ESCALATE is not.

## Completion Rule

Before declaring done, run with the same provider-specific root rules:

```text
releases action=review id="<release_id>" root="<absolute-checkout-path>"
```

This phase is complete only when the response shows
`disposition=APPROVED` and every finding from the review has a recorded
disposition: fixed, refuted with evidence, deferred to a backlog task
with a named test, or escalated through the KB. An outstanding ESCALATE blocks completion and cannot be
cleared by running the gate again. Capture the final review output before
moving on.
