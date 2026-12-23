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
and you can cite the human decision in knowledge (see Operator decisions).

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
- **Contract is ambiguous** → see Operator decisions (below).

Never delete assertions or weaken expectations just to pass.

## Triage Discovered Work

When verification uncovers work outside the task's scope, avoid adding tasks to
an in-progress release: add one only when the work is critical, and only with
explicit operator approval of that specific addition. Triage it per
`weft docs get --topic release-planning` § "Work Discovered Mid-Release".

## Operator decisions

If the failure mode is contested ("test was wrong" vs "code was
wrong"), run:

```text
knowledge action=search project_id="<project_id>" query="<contested behavior>"
```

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
