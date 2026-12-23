---
name: deploy-verification
description: >-
  Use when verifying a deployed release against its real environment.
  Triggers on phrases like "verify the deployment", "run e2e against
  deployed", "smoke test prod", "is it actually working", or any
  phase-8 request to prove deployed code works outside local checks.
---

# Deploy Verification

Use this skill after deploy status is set and the release is running
in its target environment.

## Trigger Phrases

Invoke this skill for:

- "verify the deployment"
- "run e2e against deployed"
- "smoke test prod"
- "is it actually working"
- "post-deploy verification"
- "phase 8 verification"

## Run E2E Against The Deployed Environment

Run e2e, smoke, or health checks against the deployed environment —
not local code. Use the project's documented convention for selecting
environment, credentials, and test runner. Examples:

```text
make test-e2e ENV=staging
curl -sf https://<deployed-url>/healthz
```

Do not substitute local tests for deployed verification. Local tests
prove build correctness; this phase proves the shipped system works
in the environment users hit.

## Capture Evidence

For every check, capture:

- the command run,
- the environment or base URL,
- the deployed version or commit (`git rev-parse HEAD` or service
  metadata endpoint),
- pass/fail output,
- relevant logs or response bodies,
- timestamp.

Do not claim the deployment works without captured evidence.

## Failure Classification

Run any failed check until you can name the cause. Do not assume the
test is wrong.

Classify each failure as one of:

- **Real deployed regression** → run rollback or fix-forward. Pick
  based on blast radius and the project's rollback convention.
- **Test brittleness** → write the test fix into a follow-up task for
  the next release; document the limitation in this release's deploy
  notes.
- **Environment difference** → write the difference into deploy
  notes; decide whether to fix environment, code, or test (see Operator decisions
  if uncertain).

If classification is uncertain, keep investigating or escalate via
the KB section below.

## Iterate Until Deployed Green

After fixing or mitigating a failure, re-run the deployed verification
command. Repeat until all required e2e, smoke, and health checks pass
against the deployed code.

Any other finding gets a recorded disposition, never a silent
dismissal: fixed, refuted with evidence, or deferred to a backlog task
with a named test (the review budget in `code-review-burndown`).

## File Bugs For Missed Gaps

If deployment failures expose gaps that phases 5 (code review) or 6
(test verification) should have caught, run:

```text
tasks action=create project_id="<project_id>" release_id="<next_release>" name="<gap>" description="<what was missed>" acceptance_criteria="<how to prove fixed>"
```

Do not fix the immediate issue and silently move on. Each follow-up
task MUST include objective acceptance criteria and dependencies back
to the verification gap when appropriate.

## Operator decisions

Deployment-time decisions are human decisions when they involve risk,
rollback, degraded behavior, or user impact. Run:

```text
knowledge action=search project_id="<project_id>" query="<deployment decision>"
```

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

Examples:

- rolled forward despite a non-critical smoke warning,
- rolled back because error rate exceeded threshold,
- accepted an environment-only limitation for this release.

## Completion Rule

Before declaring done, create one tracked checklist entry per check
below — in whatever task or todo tool the current harness provides
(such as TodoWrite, or TaskCreate/TaskUpdate), or as a written
checklist in the conversation when the harness has none — and mark
each off only after running the listed action:

1. **Deployed-environment checks pass.** Run the e2e/smoke/health
   command. Confirm zero failures.
2. **Failures classified and handled.** For each failure (if any),
   confirm the classification entry is recorded in deploy notes or a
   filed follow-up task.
3. **Follow-up bugs filed for missed gaps.** Run `tasks list project_id="<project_id>"
   filter.release_id=<next>` and confirm any phase-5/6 gap caught
   here is represented.
4. **Deployment-time human decisions recorded.** Read back each pivotal
   decision by its knowledge ID as described in Operator decisions.

This phase is complete only when all four checklist entries are
checked off with captured evidence.
