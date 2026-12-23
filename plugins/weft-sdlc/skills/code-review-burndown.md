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
independent read. Stop there. For weft-local deployment, resolve all
HIGH and CRITICAL findings across reviewers. Every other finding gets a recorded
disposition: fixed, refuted, or deferred to a backlog task with a
named test.

If a finding needs human input, follow Operator decisions below. Apply the
decision and re-run review only within the budget.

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
code action=review project_id="<project_id>" release_id="<release_id>" base_ref="<commit before the first release PR>" root="<absolute checkout>" code_files="<complete related file set>" guidance="<what shipped>"
```

When the schema offers `release_range` (`weft code review --help` shows
`--release-range`; an installed review provider may offer it, weft-local does
not), scope by range instead of commit
attribution lines: pass `review_kind="release" release_range="<base>..<deploy HEAD>"`
and make `code_files` every path touched in that range. Commit attribution
lines are then optional:

```text
code action=review review_kind="release" project_id="<project_id>" release_id="<release_id>" release_range="<base>..<deploy HEAD>" root="<absolute checkout>" code_files="<every path in the range>" guidance="<what shipped>"
```

Measure first: `git diff <base> <deploy HEAD> | wc -c`. A release review is one
request unless the provider documents server-side splitting; a diff beyond the
provider's limit comes back INCOMPLETE or refused as too large, and no re-run
fixes that.

For weft-local, pass `--base-ref` at deploy. A complete static pass suffices
without `weft-review.yaml` and no optional release attestation opens.
Require `attest` or a command reviewer alongside static in the tracked file
to opt into independent review. Use `weft code attest` with the pending
input ID for a required attestation. The latest attempt per reviewer counts,
even if incomplete. HIGH or CRITICAL findings from any recorded reviewer,
including an optional one, block deployment unless every blocker is an
eligible HIGH with an audited deferral. Version 1 evidence is historical.
For `release_review_required`, rerun the release review at the deploy commit.
Neither themed groups nor unscoped diagnostics certify a release.
After fixing findings, commit and rerun the complete scoped review. Escalate
to the operator if the related set cannot be reviewed together.

## Severity Order

On weft-local, fix CRITICAL findings and protected HIGH findings first.
Only HIGH findings in code quality, testing, best practices or file integrity
are eligible for audited deferral. Resolve unfamiliar categories with the
provider. Record a disposition for every finding, including MEDIUM, LOW and INFO.

## Fix Discipline

For every finding, do one of:

- **Fix the code.** If behavior changed, add or update a test in the
  same PR.
- **Request a decision** when human input is required (see Operator decisions below).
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

## Operator decisions

When the correct fix depends on human preference, product scope, or
contested priority, run:

```text
knowledge action=search project_id="<project_id>" query="<ambiguity>"
```

If search returns zero, run a known positive-control query. Try shorter
terms and allow for projection delay before concluding there is no match.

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

Apply the decision. Re-run review only within the budget.

## Re-review Within the Budget

**Review budget.** Each change gets one automated weft review, plus at
most one independent read. Do not run further rounds.

**What blocks.** For weft-local deployment, every HIGH and CRITICAL
finding blocks until fixed or covered by an eligible audited deferral.
Recording a rebuttal in your ledger does not change a reviewer’s result.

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

A complete NEEDS_REVISION result can qualify for audited deferrals.
For eligible HIGH findings across reviewers at deploy, give the operator the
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
