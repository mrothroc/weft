---
name: code-review-burndown
description: >-
  Use when running or fixing weft code review findings for release
  artifacts. Triggers on phrases like "run code review", "review the
  code", "check the implementation", "find issues in the artifacts",
  or any phase-5 request to burn down implementation findings before
  completion or deploy.
---

# Code Review Burndown

Use this skill after implementation artifacts exist and before
claiming the work is complete.

## Trigger Phrases

Invoke this skill for:

- "run code review"
- "review the code"
- "check the implementation"
- "find issues in the artifacts"
- "review the release artifacts"
- "phase 5 review"

## Operating Pattern

Follow this exact pattern:

```text
Run the code review tool in weft on the artifacts from the release.
Fix the blocking findings it reports, within the review budget below.

The review budget is one automated weft review plus at most one
independent read: do not run further rounds. Only CRITICAL findings,
and HIGH findings about security, isolation or data loss on the
increment's real user path, block. Every other finding gets a recorded
disposition: fixed, refuted, or deferred to a backlog task with a
named test.

If anything needs human input:
1. Run knowledge action=search project_id="<project_id>" query=... — the user may have decided
   this before.
2. If search returns zero, first run a known positive-control query. A zero can mean no prior decision, overly specific terms, or projection delay; try shorter terms or synonyms and retry recent writes. Only then, if no prior decision exists, STOP and present exactly 3 options.
3. Run knowledge action=decide to record the user's choice.
4. Apply the decision and re-run review.

Do not dismiss findings silently. For each finding, fix it,
escalate it, or document why it is not actionable.
```

## Run The Review

Run review on the release artifacts, keeping a change's related files,
including changed callers and tests, together in one call:

```text
code action=review code_files="<comma-separated related files>" guidance="<what changed and what to scrutinize>"
```

For weft-local results, use `review_scope`, `checks_run`, `check_results`,
and `limitations` to interpret the scoreless structural outcome. A clean
static result covers the files and rules that ran. Verify behavior through
the project's build, test and acceptance checks.

Batching keeps cross-file findings, such as a changed caller without its test,
visible. Split into themed groups only after a real refusal, such as the review
byte budget, keeping interacting changed files together, and read every group's
verdict. An incomplete evaluation is not a pass. The exception: never split or
re-run after a refusal whose details carry `retryable: false`.

**A review refusal whose details carry `retryable: false` is terminal: stop, do
not retry, split or re-run, and report to the human.** The refusal fails the same
way on every attempt, so a retry, a split batch or a re-run only adds load. Key on
the details, not on one provider's error code; a capacity refusal such as
`SERVICE_BUSY` is one example. Stop reviewing and report the error code, the
`session_id` and any `retry_after_seconds` to the human.

For the deploy gate, run one release-scoped review: pass `project_id` and
`release_id` together, with an absolute `root` at a clean checkout of the commit
being deployed, and name the release's complete related file set:

```text
code action=review project_id="<project_id>" release_id="<release_id>" root="<absolute checkout>" code_files="<complete related file set>" guidance="<what shipped>"
```

The gate reads only the latest release-scoped review and requires a complete
evaluation bound to the deploy commit. With weft-local it reads the internal
stored evidence, which continues to satisfy the review check when eligible
even though the public result is scoreless. HIGH or CRITICAL findings make the review
NEEDS_REVISION. The local deploy gate can accept that verdict with audited
deferrals for every blocking finding when all are eligible. A newer attempt,
even an incomplete one, supersedes the older review. Themed groups or an
unscoped review cannot substitute. After fixing findings, commit, then re-run the complete
scoped review. If the complete set cannot be reviewed in one call, escalate to
the operator rather than deploying on group verdicts.

## Severity Order

Only CRITICAL findings, and HIGH findings about security, isolation or
data loss on the increment's real user path, block the workflow. Fix
those.

Every other finding — a HIGH that does not qualify, MEDIUM, LOW and
INFO — gets a recorded disposition, never a silent dismissal. The
review budget below says how.

## Fix Discipline

For every finding, do one of:

- **Fix the code.** If behavior changed, add or update a test in the
  same PR.
- **Escalate via KB.** When human input is required (see KB
  Escalation below).
- **Document non-actionable.** Write the rationale into the release
  description, task description, or PR body — with concrete evidence,
  not hand-waving.

Do not dismiss findings silently. Do not hide findings by adding
review-skip comments, deleting tests, or narrowing review scope.

## Design-Level Findings

If a finding requires design changes rather than a direct code fix,
do not make an unplanned architecture change in place. Avoid adding tasks to an
in-progress release: add one only when the work is critical, and only with
explicit operator approval of that specific addition. Triage it per
`weft docs get --topic release-planning` § "Work Discovered Mid-Release". Run:

```text
tasks action=create project_id="<project_id>" needs_design=true release_id="<upcoming, new or backlog release id>" name="<gap>" description="<finding>" acceptance_criteria="<...>"
```

Record any prerequisites for downstream implementation and route the new task
through design review. Claims in `weft-local` skip dependency checks. Before
dispatching implementation, list the blockers and verify their status using the
`dependency-management` topic.

Examples: missing migration strategy, compatibility trade-off,
cross-cutting auth or storage decision.

## KB Escalation

When the correct fix depends on human preference, product scope, or
contested priority, run:

```text
knowledge action=search project_id="<project_id>" query="<ambiguity>"
```

If no prior decision exists, STOP and present exactly 3 options. After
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

Apply the decision. Re-run review only within the budget.

## Re-review Within the Budget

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
blocking count is not falling, stop and bring the operator a scope
decision: cut, fail closed, defer or split.

For a complete NEEDS_REVISION review at deploy, give the operator the
four recorded values for audited deferrals and follow `deploy-ceremony`.
Use the latest finding references and name each test in the linked task's
acceptance criteria. CRITICAL findings and HIGH security, isolation, or
data-loss findings always block this path.

When the budget allows a re-review, run it over the ORIGINAL review's
inputs, unchanged. Keep the first call's `code_files` and its
substantive `guidance` — save them to a file if needed — and pass the
same text again:

```text
code action=review code_files="<original files>" guidance="<original guidance, unchanged>"
```

Reuse is byte-for-byte. Do not rewrite, summarise, or "improve" the
guidance between reviews: the reviewer judges the current tree from
evidence, and your narrative of what changed invites it to accept that
narrative instead. The file set is never narrowed to the files the fix
touched; when a fix adds a new file, the re-review uses the original
set plus that file, with the guidance unchanged.

Keep a separate ledger of every finding's disposition outside the
guidance — fixed (with commit or ref), refuted (with evidence),
deferred (with a task). Keep it somewhere the reviewer never reads:
the PR body, a ledger file, or task progress notes. Never put
"what changed", "fixed X", or "nothing changed" into the guidance.

This phase is complete when no blocking finding remains and every other
finding has a recorded disposition. Run the review within the budget
and capture the output before declaring done.
