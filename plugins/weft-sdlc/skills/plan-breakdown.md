---
name: plan-breakdown
description: >-
  Use when turning an agreed plan into weft releases, epics, journeys,
  tasks, acceptance criteria, and dependencies. Triggers on phrases
  like "build out release", "break down this plan", "create releases
  for this", "implement this plan with epics", "structure this work
  into tasks", or any request to convert a plan into executable weft
  work.
---

# Plan Breakdown

Use this after brainstorming and before dispatch. The output is a
weft hierarchy agents can claim, verify, and complete.

## Trigger Phrases

Invoke this skill for:

- "build out release"
- "break down this plan"
- "create releases for this"
- "implement this plan with epics"
- "structure this work into tasks"
- "turn this into weft tasks"

## Read The Contract First

Before creating entities, you MUST read the weft process docs:

```text
weft docs get --topic release-planning
weft docs get --topic dependency-management
weft docs get --topic acceptance-criteria
weft docs get --topic design-documents
```

These docs are the contract.

## One Ticket, One Plan

Weft sits below the team tracker. A ticket in GitHub Issues, Linear, or Jira
carries the feature, its benefit and team triage; **one ticket becomes one weft
release** (or an epic inside one) that you break down here. The tasks, their
ordering, acceptance criteria, gates and evidence stay inside that plan — not in
the tracker. Do not import tickets as tasks and do not export weft tasks as
tickets; there is no tracker sync.

Size the ticket before you break it down. One ticket is one of three plan
sizes, and the size decides whether the work has a release record:

- **One release:** a single independently deployable increment. Example: a bug
  ticket for a login redirect becomes one release whose tasks are reproduce,
  fix, and add a regression test.
- **A release train:** an arc of releases too large for one reviewable
  increment, deploying from the same checkout. Example: a ticket for "support
  OAuth providers" becomes one release per provider. Every release in the train
  carries the ticket label.
- **A one-off job:** work with no release plan: a one-off probe, backfill, or
  small change that is not reviewed and deployed as a release. Example: a
  one-off data backfill.

Plan size and execution are separate choices. A one-off job can run through
foreground ad hoc dispatch (`weft tasks dispatch --placement adhoc`), a pool
worker, or the user's own agent; a release task can also be dispatched ad hoc.
Choose execution after sizing, using the engine decision in
`weft docs get --topic release-planning` § "Choose An Engine For Ad Hoc
Dispatch" and the checklist in § "Before Your First Ad Hoc Run".

Plan at the size you chose. Link the weft work back to its ticket with a release
label, `ticket:<system>:<id>` — for example `ticket:github:owner/repo#123` or
`ticket:linear:ABC-123` — on every release, and on every release in a train. A
one-off job carries the same string in its task description or prompt. Find the
work a ticket produced with:

```text
weft releases list --label "ticket:linear:ABC-123"
```

The label convention and the sizing rule are in
`weft docs get --topic release-planning` § "Where Weft Fits"; the execution
choice is in § "Plan Size And Execution Are Separate".

## Locate The Release By Label

Before filing ANY task into a release, or moving a task between
releases, you MUST locate the target release by label. Never page a
bare listing and infer that a release is absent from what came back.

```text
releases action=list project_id="<project_id>" label="repo:<name>"
```

`label` is exact-match on a SINGLE label: one label per call, no
substring matching, and no way to pass two labels in one call.

A response with `has_more=true` is an INCOMPLETE listing. Concluding
"that release does not exist" from a bare listing is therefore invalid
— the rows you received look exactly like a whole answer. Narrow by
label instead of paging blindly.

The `repo:` label is the one that decides deploy-gate targeting and
agent dispatchability. The deploy gate fails CLOSED on a `repo:` mismatch:
a task filed under a release whose `repo:` label names a different
repository cannot be deployed AND cannot be reached by a dispatched agent.

## Pre-Create Checkpoint

Before the FIRST release, epic, journey, or task create in a breakdown,
record a checkpoint (in the conversation or the breakdown's notes) that
holds both of these:

1. Each contract topic named in "Read The Contract First", with
   whether the read succeeded. A failed or empty read is not a read.
2. The exact-label release lookup's result: the matching release id, or
   an explicit "no release carries this label; creating one".

If either is missing, do not create anything — no release, epic,
journey, or task — until the checkpoint is complete. The checkpoint is
the precondition of the first create, not a report written afterwards.

If you resume this breakdown later, you may link the earlier
checkpoint's evidence instead of repeating the reads, but only if it
is from this same breakdown. A checkpoint from another breakdown, or
from a different release, is not evidence for this one.

## Build The Right Hierarchy

You MUST map scope to the correct entity:

- Project: durable product, repo, initiative, or bounded system.
- Release: independently deployable increment with a gate.
- Epic: coherent feature area inside a release.
- Journey: user or operator workflow crossing tasks.
- Task: one claimable unit with objective acceptance criteria.

Do not flatten a release into one mega-task or invent hierarchy for
decoration. Every entity MUST make execution or review clearer.

## Size And Order The Release

Use the release size guidance below and prioritize tasks by WSJF. During
planning, pull items in from the backlog when appropriate. Work
discovered mid-release goes to an upcoming release or a new one in the same train
(same `train:` and `repo:` labels) or to the backlog. Avoid adding tasks to an
in-progress release: add one only when the work is critical, and only with
explicit operator approval of that specific addition. The rules are in
`weft docs get --topic release-planning` § "Release Size", § "Planning From the
Backlog" and § "Work Discovered Mid-Release".

**First increment.** Each release is the smallest slice a real user can
use end to end. Hardening, generalisation and test-infrastructure work
go to the backlog unless they block that path. The planning question
is: "Does the user need this for the next increment?"

## Size Each Release For One Review

A release deploys only after one complete release-scoped code review
at the deploy commit (`weft docs get --topic release-deploy-ceremony`).
On weft-local the latest attempt per reviewer counts. The gate cannot
combine approvals from themed groups. A release whose related files cannot be
reviewed in a single call therefore has no normal path to deployment:
it ends at an operator decision. Follow Operator decisions below.

- **The gate reviews the release, not the pull request.** Several
  well-sized PRs in one release are still one review of all their files.
  Keeping PRs small helps PR review but does not fix this.
- **Split along deployable seams while planning.** If the work divides
  into increments that can ship independently, make them separate
  releases with explicit dependencies. Do not wait until deploy time to
  discover the release is too large to review.
- **Know your provider's limits from the provider, not from this skill.**
  An agentic provider caps its exploration turns and may bound the diff
  it puts in the prompt. Its INCOMPLETE result reports the files it
  covered and the files it did not. Treat a release-sized review that
  ends INCOMPLETE for capacity as a release-size problem, not a reason to
  reroll.
- **Measure the cumulative release diff after each merge.** Compare the
  cumulative release diff — `git diff <base> HEAD | wc -c` and the changed
  file count — against the limits named in your review provider's most recent
  size report or refusal. Take those limits from the provider, not from a
  copied number. Move the remaining unstarted tasks to a follow-up release
  with an explicit dependency before crossing them, and say so in both release
  descriptions. A range-scoped review counts every first-parent commit in its
  window, including interleaved commits from other releases.
- **Split before tasks merge.** Split a release before its tasks merge. Never
  move a completed (merged) task between releases: change evidence is bound to
  the release named at review time and cannot be renewed after main passes the
  squash. If a merged release is too big, keep its tasks together and bring
  the size decision to the operator.

**Size by the subset the provider actually reviews.** When the review
provider's release review selects and reports a subset of the release diff,
size the release by that reported subset and the provider's limits for it. The
whole-diff comparison remains for providers that review every file, including
weft-local's default static pass. Subset sizing helps only the release review:
each task's change review still covers its whole change, so a large task still
needs splitting. At planning time the subset is an estimate of the files
several tasks will touch, so related tasks are still grouped and a release of
unrelated tasks risks a full read.

Observed on one release: eight PRs, 123 related files, with a correct
base ref and full roster. The review was force-submitted at its iteration
reserve with most files uncovered, and no batching could satisfy the
gate.

## Compose The Release From The WSJF Ranking

Compose a new release from the top of the WSJF ranking across the backlog and
all planned releases, not from whichever planned release happens to be next.

Re-measure each candidate task's premise against current main before scoring it
or pulling it into a release. Use `weft docs get --topic agent-supervision`
§ "Pre-dispatch premise check" for the method. If the premise is stale, record
the commit or PR that fixed it on the task and leave the task out of the release.
Include the stale premise in that record.

With weft-local, run `weft releases suggest --project-id <project_id>` to
preview the ranked roster. Use `--max-tasks N` to set a positive task cap.
Review blocked groups and unscored work before adopting the proposal. The
command leaves assignments unchanged and does not check premises.

Rank the remaining candidates by WSJF (`weft docs get --topic release-planning`
§ "WSJF Prioritization"), respect dependencies, and take from the top until the
release reaches the size cap in § "Release Size". A task already sitting in a
later planned release is a candidate like any backlog task.

Do not add work to an in-progress release without the operator's approval of
that specific addition (§ "Work Discovered Mid-Release"). When your storage
provider enforces this with an audited approval on the addition, supply the
approval the operator gave; never work around the refusal.

## Acceptance Criteria

Every task MUST have objectively verifiable acceptance criteria.
Write criteria as commands or evidence an LLM agent can execute and
check without asking what "done" means.

Valid examples: `go test ./pkg/foo` exits zero; file exists at
`pkg/foo/bar.go` and exports symbol `NewBar`; `curl -sf "$BASE_URL/healthz"`
returns HTTP 200 and body `{"status":"ok"}`.

Invalid examples:
`code works`, `feature is complete`, `tests look good`.

Every task MUST include structural and behavioral evidence. Add
no-stub checks when the task could be satisfied by placeholder code.

Do not add a release-closing end-to-end test (a "capstone") by default.
Plan one only when the behavior is observable only through the shipped
binary across real process boundaries, needs fixtures authored
independently of the mapping under test, or must survive an upgrade from
an older binary; otherwise the task's own criteria carry the evidence. See
`release-planning` § "Release Verification Is Proportionate".

## Dependencies Are Mandatory

If one task depends on another task's output, you MUST create an
explicit dependency:

```text
tasks action=add_dep task_id="<blocked>" depends_on_task_id="<blocker>"
```

Implicit ordering is invalid. Do not rely on list order, names, or
agent memory. Do not add thematic dependencies for work that can run
in parallel.

Record explicit planning intent in the task description or acceptance criteria.
Copy the prerequisite’s full task ID into `[[requires: 24]]` or
`[[requires: 5f1a82be04c9d031]]`, and create the dependency above with the
declaring task as `task_id`. Use `[[follows-from: 24]]` to record provenance
without declaring a dependency. Place `[[plan-role: capstone]]` on the single
task meant to run after the rest of the release. Its prerequisite chain may
span several edges. Place `[[plan-role: integration]]` on tasks that
integrate the release's plannable component work. For each such task, create a
direct dependency in the direction the work requires with every plannable
task without the integration role. For partial integration work, describe
the actual prerequisites and create those dependencies.

Write each declaration on one line in lowercase, with optional ASCII spaces
or tabs around the kind, colon and value. Keep examples in inline backtick
spans or top-level backtick or tilde fences so plan review treats them as
literal text. When a task dependency spans two assigned releases, record a
direct release dependency from the dependent task’s release to the
prerequisite’s release. See the `dependency-management` topic for the command.
An unassigned prerequisite still needs the direct task edge.

Weft-local reports missing links, unresolved typed prerequisites, stale
description labels, edge-free multi-task releases, and capstone orphans as
advisories. It reports missing direct links for marked integration tasks by
task ID and skips that check when task dependencies are unavailable.
Update a standalone `Backlog` or old `Release: <id>` label when reassigning a
task. Retry the review if dependency evidence is unavailable.

Claims in `weft-local` skip dependency checks.
Before dispatching implementation, list the blockers and read their current
statuses using the `dependency-management` topic.

## Design-Required Tasks

Tasks against existing code MUST be created with `needs_design=true`
when they require porting, migration, adaptation, pattern matching,
contract changes, or careful integration with current behavior.

If the agent must understand existing architecture before coding,
that task needs design. Cross-reference `plan-structure`.

## Operator decisions

When scope, priority, or architecture is ambiguous, you MUST search
for a prior human decision first:

```text
knowledge action=search project_id="<project_id>" query="<ambiguity>"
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

## Review Before Dispatch

For full plan review with an agentic provider that requires a checkout, use
an absolute path within its configured `review_roots` and keep the checkout
current with its upstream. Omit the `root` argument when weft-local serves the
review. Its structural plan review accepts the release identifier alone.

After the breakdown, you MUST run plan review:

```text
releases action=review id="<release_id>" root="<absolute-checkout-path>"
```

When weft-local serves the result, read the structural checks, completion,
and limitations with `disposition`. `APPROVED` reports the rule outcome.
The release update runs its own transition gate against current data.

Do not dispatch until the plan review is APPROVED and every finding has
a recorded disposition. If the plan review returns anything else —
unresolved blocking findings, REJECT, ESCALATE, or no verdict — stop
breaking down and hand off to the `plan-review-burndown` skill. Pass it the release id
and the review result: the disposition and the review session id. Do
not keep creating entities while a review outcome is unresolved.

The burndown skill works the findings within its review budget.
