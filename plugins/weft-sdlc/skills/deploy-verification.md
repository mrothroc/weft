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
  notes; decide whether to fix environment, code, or test (KB
  escalation if uncertain).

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

## KB Escalation

Deployment-time decisions are human decisions when they involve risk,
rollback, degraded behavior, or user impact. Run:

```text
knowledge action=search project_id="<project_id>" query="<deployment decision>"
```

If no prior decision exists, STOP and present exactly 3 options. After
the user decides, run:

```text
knowledge action=decide project_id="<pid>" title="<decision>" rationale="<why>" decided_by=human
```

Examples:

- rolled forward despite a non-critical smoke warning,
- rolled back because error rate exceeded threshold,
- accepted an environment-only limitation for this release.

Keep the identifier the decide response returned (`decision_id`, or
the record's `id`) and read that record back with
`knowledge action=get decision_id="<that id>"`. Cite that identifier —
never the first ranked search hit (`results[0]`) — as the authority for
the change.

Search is a projection and can lag a write: an empty search after a
`decide` is not evidence the decision is absent, and a KB write is
permanent — never repeat a `decide` because a later search came back
empty. An ambiguous or timed-out `decide` must be reconciled before any
retry: `get` by the returned id if one came back, otherwise search for
the exact title with a known positive control. A rising search count
under concurrent writers is not proof the record is yours.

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
4. **Deployment-time human decisions recorded.** Run `knowledge action=search project_id="<project_id>" query="<deployment decision>"` and confirm any pivotal decisions
   from this verification phase are persisted.

This phase is complete only when all four checklist entries are
checked off with captured evidence.
