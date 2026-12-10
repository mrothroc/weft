---
name: test-verification-burndown
description: >-
  Use when verifying tests for affected work or burning down failing
  test suites. Triggers on phrases like "verify tests pass", "check
  tests", "run the test suite", "are tests passing", "make tests
  green", or any phase-6 request to prove implementation correctness.
---

# Test Verification Burndown

Use this skill after implementation and code review fixes, before
completion or deploy.

## Trigger Phrases

Invoke this skill for:

- "verify tests pass"
- "check tests"
- "run the test suite"
- "are tests passing"
- "make tests green"
- "phase 6 verification"

## Run The Right Test Scope

Run the test suite for affected packages. For Go packages, that
usually means:

```text
go test ./pkg/X/...
```

For other languages or projects with a documented runner (such as
`make test`), run the project's documented command. Do not invent or
assume a project-specific deploy or canary command is universal.

## Failure Rule

ANY test failure must be addressed before work is done. Iterate until
the affected suite is green.

Do not run `t.Skip` to get a green run. `t.Skip` is not a fix unless
the user explicitly chose to disable that test as a product decision
and the decision was recorded via `knowledge action=decide`.

## Flake Triage

When a failure looks flaky:

1. Re-run the failing test 3-5 times to classify it. Run:
   ```text
   go test -count=5 -run "TestName" ./pkg/X/...
   ```
2. If it reproduces every time, fix the code or the test.
3. If it reproduces intermittently, isolate the cause and make it
   deterministic (fix the race, add the missing wait, mock the
   non-deterministic input).

Do not raise timeouts blindly. Do not mark a race or ordering bug as
"probably flaky" without evidence.

## Race Checks

When the touched code involves concurrency, scheduling, shared state,
goroutines, channels, locks, caches, or worker orchestration, run the
race detector where supported:

```text
go test -race ./pkg/X/...
```

Race failures are real failures until proven otherwise.

## Coverage Rule

Every new code path needs at least one test that exercises it. For
bug fixes, write or update a regression test that fails before the
fix and passes after it.

If a path cannot be tested directly, add the nearest objective
verification (integration test, log assertion, manual repro steps in
the PR body) and write into the PR body why direct coverage is not
practical.

## Fix Discipline

When tests fail, decide from evidence:

- **Code is wrong** → fix the implementation.
- **Test is wrong** → fix the assertion, fixture, or setup.
- **Contract is ambiguous** → run KB escalation (below).

Never delete assertions or weaken expectations just to pass.

## Triage Discovered Work

When verification uncovers work outside the task's scope, avoid adding tasks to
an in-progress release: add one only when the work is critical, and only with
explicit operator approval of that specific addition. Triage it per
`weft docs get --topic release-planning` § "Work Discovered Mid-Release".

## KB Escalation

If the failure mode is contested ("test was wrong" vs "code was
wrong"), run:

```text
knowledge action=search project_id="<project_id>" query="<contested behavior>"
```

If search returns zero, first run a known positive-control query. A zero can
mean no prior decision, overly specific terms, or projection delay; try shorter
terms or synonyms and retry recent writes. Only then, if no prior decision
exists, STOP and present exactly 3 options. After
the user decides, run:

```text
knowledge action=decide project_id="<pid>" title="<decision>" rationale="<why>" decided_by=human
```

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

Then update tests or code to match the decision.

## Completion Rule

Before declaring done, run each command below and capture output.
Create one tracked checklist entry per command — in whatever task or
todo tool the current harness provides (such as TodoWrite, or
TaskCreate/TaskUpdate), or as a written checklist in the conversation
when the harness has none — and check it off only after the listed
condition holds:

1. **Affected test suites pass.** Run the test command from "Run The
   Right Test Scope" above. Confirm zero failures.
2. **Required race checks pass.** Run `go test -race ./...` (or the
   targeted variant). Confirm zero races.
3. **New code paths have test coverage.** Confirm by reading the
   diff: every new branch, function, or condition is exercised by at
   least one test.
4. **No failures were skipped or hidden.** Run `grep -rn "t.Skip" .`
   on changed files; confirm any new skip is documented in a recorded
   decision.

This phase is complete only when all four checklist entries are
checked off with captured evidence.
