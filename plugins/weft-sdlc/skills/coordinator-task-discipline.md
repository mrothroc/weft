---
name: coordinator-task-discipline
description: >-
  Use when working with weft release tasks, dispatching subagents for
  release work, coordinating N tasks in parallel, or when tool
  responses include pattern_guidance about task claiming. Also use
  when responding to any affirmation or directive that initiates a new
  dispatch cycle — short replies like "go", "go for it", "do it",
  "burn it down", "proceed", "yes please" mid-conversation are still
  fresh dispatches and must trigger this skill. Guides the
  claim -> work/dispatch -> complete lifecycle so release automation,
  promotion, and supervision metrics can observe real progress.
---

# Coordinator Task Discipline

Use this skill before touching any weft release task or dispatching any
subagent for release work. Task lifecycle is not bookkeeping — it is
the control surface the system uses to help you.

## In-flight coordination flows

If you've been coordinating tasks in this session and the user issues a
brief affirmation or directive ("yes", "go", "go for it", "do it",
"burn it down", "proceed"), that is STILL a fresh dispatch cycle. Re-
invoke this skill via the Skill tool — do not trust prior context to
substitute for the formal invocation. The discipline lives in the
invocation, not in remembered intent.

Long-running coordination flows make every step feel like "continuing
prior work" rather than "starting a task." That's the trap. Every
dispatch IS the start of a coordination cycle. The check costs one
tool call; the missed claim costs you the lifecycle.

If you do not claim, the system cannot help you:

- `release_in_progress` preconditions depend on claim transitions.
- Move a release to `in_progress` before claiming its tasks; the first claim
  does not start the release for you.
- Supervision metrics depend on tasks moving through the lifecycle.
- Stale `todo` tasks look unstarted even when code shipped.

When tool responses include `pattern_guidance.required_actions`,
perform each action at its applicable lifecycle step and within the caller's
role. Treat `pattern_guidance` as a contract, not a suggestion. Satisfy claim
prerequisites before coding or manual dispatch; completion comes only after
verification, even when a next-action hint lists it earlier.

Read that contract within the ownership rules in
`weft docs get --topic agent-supervision`. A manually dispatched executor reports
readiness; its coordinator verifies and completes. A solo agent owns both steps.
In a managed workflow, the worker owns stage advancement and terminal reporting;
do not manually claim or complete around it. A generic next-action hint does not
grant completion authority or override these roles. Report a contradictory hint
with the task and role rather than performing an action outside that role.
These skill instructions are advice, not an enforced authorization boundary.

## Foreground ad hoc handoffs

Run a task with foreground ad hoc dispatch by default: it runs the selected
workflow once on a provisioned checkout, needs no worker registration or running
daemon, and retains the result on a local branch. Choose `--placement pool`
instead when many queued tasks should be drained by long-lived workers, or for
push-based remote execution. Use a manual lane — you or another agent does the
work directly and records completion — for work no engine should run, or an
operator-only step. Start with `weft tasks dispatch --help`, then read the
foreground example in `weft docs get --topic agent-supervision`. Ad hoc dispatch
has no detached mode: it always runs in the foreground.

Enroll authority once for the checkout, then dispatch a stored task:

```sh
weft adhoc enroll --root <checkout>
weft tasks dispatch <task-id> --placement adhoc --root <checkout> --executor <engine> --model <model>
```

`--root` for enrollment must be an absolute existing directory; `--json` emits
the public enrollment snapshot and `--rotate` explicitly rotates the enrolled
issuer after its durable drain checks. Add `--workflow <name>` when the task has
no resolved workflow, and note that an executor may require `--model` (the `pi`
adapter, for example). A storage provider may require its own issuer enrollment
before dispatch; see that provider's documentation.

The result lands on a local branch `weft/lease/<id>` in the source repository.
Runs never push. Inspect the branch, run the gates, then merge or cherry-pick it
through the normal review path. When a run escalates,
`weft workspace recovery-list --root <checkout>` lists retained workspaces and
read-only recovery guidance; `weft adhoc recover-binding` audits and settles one
retained task binding. Never edit runtime authority files by hand.

A taskless ad hoc prompt creates no task to claim. In a manual task handoff,
the executing agent owns the claim. Save the run ID, the retained result
branch, and its base and head when reported. Read the final `outcome=` with
the exit table in dispatch help. Start with `weft run --help` and use
`weft run inspect --run-id "$run_id"` from the source checkout to inspect a
retained engine failure using the saved ID. The coordinator reviews the output
and reruns the acceptance checks independently. Check task completion and any
gate verdict separately from run success.

### The private ad hoc store

Ad hoc dispatch always provisions a private Git store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote destinations under cooperative
execution; it provides no network confinement. Runs never push, and the result
still lands on a local branch `weft/lease/<id>` in the source repository. See
[ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.

## Operator decisions

For a project choice about scope or priority, first search
`knowledge action=search project_id="<project_id>" query="<domain terms>"`.
For a blocking run decision, follow the parked run procedure in
`agent-supervision` and avoid filing a duplicate project question.
See `weft docs get --topic agent-supervision` § "Which escalations the coordinator clears" for mechanical escalations the coordinator clears versus those that go to the operator.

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

## Pre-dispatch premise check

Run this before any dispatch in the cycle, alongside the claim discipline below.
Re-read the task, its dependency edges and its release as they stand now rather
than as you remember them; locate each named file and symbol in the target
checkout at a **recorded revision** (record the commit SHA, so a moved symbol is
distinguishable from a wrong one); derive the fence from an importer/consumer
search rather than from the task text (`agent-dispatch-burndown` § "Fence
derivation"); and mark every load-bearing claim **observed**, **inferred** or
**unverified** in the brief you send. Each of these checks is cheaper here than
the repair after an agent refutes it.

Claims in `weft-local` skip dependency checks.
Before dispatching implementation, run `tasks action=list_deps task_id=<task_id> direction=blocked_by`
for the task and use `tasks action=get` to verify each blocker is `completed`.

**Required: the parent release is in_progress.** Before every claim and every
dispatch, read the parent release (`releases action=get id="<release_id>"`) and
proceed only when its status is `in_progress`. If it is `planned` or any other
status, do not claim and do not dispatch. Design-required (`needs_design`)
claims are included: claiming one starts the design work. Starting a release is
a planning decision; move one to `in_progress` only when you were asked to start
it (`agent-dispatch-burndown` § "Required Check: The Parent Release Is
in_progress").

## Non-negotiable Rule

For solo work and manual delegation, every implementation task MUST move through:

```text
claim -> work or dispatch -> verify -> complete
```

The claim comes before the work, and **the head that does the work
invokes it**: you claim what you implement yourself; an agent you
dispatch claims its own task as its first action. Run
`tasks action=complete` when the work returns and acceptance evidence is
verified.

File work discovered during a release per `weft docs get --topic release-planning`
§ "Work Discovered Mid-Release". Avoid adding tasks to an in-progress release:
add one only when the work is critical, and only with explicit operator approval
of that specific addition.

## Case 1: Solo Work

For one task you will implement yourself:

1. Run `tasks action=claim task_id="<id>" agent_id="<your_id>"`.
2. Enter the work state before you start:
   `tasks action=update task_id="<id>" agent_id="<your_id>" status=in_progress`
   (on the stock workflow; a custom workflow names its own work state).
   Completion needs that checked work state after the last claim: completing
   straight from `claimed` is refused with `release_check_required`.
3. Implement the work.
4. Run the acceptance command(s) and capture the output.
5. Run `tasks action=complete task_id="<id>" agent_id="<your_id>"
   summary="<evidence>"`.

Do not leave a task in `todo` or `claimed` after code ships. Run
`tasks action=get` to confirm `status=completed` before moving on.

## Case 2: Single Dispatched Subagent

For one task delegated to one subagent:

1. Do NOT claim the task yourself. Prepare a prompt instructing the subagent to run
   `tasks action=claim task_id="<id>" agent_id="<its own id>"` as its
   FIRST action, then read the task back (`tasks action=get`) and confirm
   the claim landed under that agent's id.
2. Spawn the subagent with a prompt that includes `task_id`, release
   context, acceptance criteria, scope boundaries, and expected
   evidence shape.
3. Record that the subagent owns that `task_id` (as a tracked checklist item
   in whatever task tool your harness provides — see Case 3 for the format).
4. When the subagent returns, run the AC commands yourself or inspect
   the evidence the subagent supplied.
5. Run `tasks action=complete task_id="<id>" agent_id="<id>"
   summary="<evidence>"`.

The coordinator owns the lifecycle OUTCOME -- that every task reaches a
verified terminal state, and that nothing is left claimed-but-abandoned.
It does not own the claim on work it dispatches. **The head that will
author the design invokes the claim**: yourself for work you do, the
executor for work you delegate to a subagent or external executor. ADR
0001 Amendment 4 decides this.

Do not claim on a dispatched executor's behalf. The claim-time authorship
check compares the approved design's author against the claimant; a claim
taken before any design exists returns `NOT_APPLICABLE`, and since that
check runs only on the claim path it never re-runs. Pre-claiming does not
fail the check -- it removes the check's subject, so the guarantee is
never evaluated rather than refused.

What you still own at claim time is VERIFICATION: after dispatching, read
the task back (`tasks action=get`) and confirm the executor's claim
landed under its own agent_id. Do not take the executor's word for it. If
the executor never claims, that is your signal to intervene -- the same
signal the old pre-claim was trying to buy, obtained without removing the
authorship check's subject.

Where a task is already claimed and a different head must take over, the
handoff is an audited waiver carrying actor and reason
(`design_cleared_by` / `design_cleared_reason` with the claim), never a
silent re-claim.

## Case 3: Parallel Dispatched Subagents

For N subagents working N tasks:

1. Identify the exact N task IDs by running `tasks list project_id="<project_id>" filter.release_id=...`.
2. **Create one tracked checklist item in whatever task tool your harness
   provides per task** with format:
   `<agent_id> -> <task_id> -> <expected files/evidence>`.
3. Do NOT claim the tasks yourself. Each prompt MUST include exactly one
   `task_id` and instruct that agent to claim it as its first action. Each
   brief also carries the premise record — the task's current state, its
   dependencies, each named symbol located at a recorded revision, and the
   fence derived from the consumer search (see `agent-supervision` §
   "Pre-dispatch premise check").
4. Spawn the N subagents, then read each task back
   (`tasks action=get`) and confirm every claim landed under its own
   agent's id. A task still in `todo` after dispatch is your signal to
   intervene -- that check replaces what the old pre-claim was buying.
5. As each subagent returns, run the task's AC commands or inspect
   the evidence. Update the tracked checklist item with the verification
   result.
6. Run `tasks action=complete` for that exact task before moving to
   any unrelated wrap-up.
7. Before declaring the batch done, walk the tracked checklist. Confirm
   every item is one of: `completed` (with evidence summary),
   `blocked` (with reason filed as a follow-up), or `released` (with
   reason).

Never spawn a parallel batch first and "clean up task status later".
That is how shipped code stays invisible to the release lifecycle.

## Track Release Size After Each Merge

After each merge, add a tracked checklist item for the release-size check.
Compare the cumulative release diff with the limits named in your review
provider's most recent size report or refusal, using
`git diff <base> HEAD | wc -c` for the byte count and
`git diff --name-only <base> HEAD | wc -l` for the file count. Compare the
release's related files and diff bytes with the provider's measured per-call
capacity: read that capacity from the covered list in an `INCOMPLETE` result
using `plan-breakdown` § "Size Each Release For One Review". Take those limits
from the provider itself, never from a number copied into a doc. Move the
remaining unstarted tasks to a follow-up release with an explicit dependency
before crossing them, and say so in both release descriptions. A range-scoped
review counts every first-parent commit in its window, including interleaved
commits from other releases. Record the merged commit, measurements, and
comparison in the item before checking it off.

Split a release before its tasks merge. Never move a completed (merged) task
between releases: change evidence is bound to the release named at review time
and cannot be renewed after main passes the squash. If a merged release is too
big, keep its tasks together and bring the size decision to the operator. Use
`agent-dispatch-burndown` § "Keep The Release Reviewable" for the diff
commands and what to do when the release approaches capacity.

## Replacing a refuted premise

When a dispatched agent refutes a premise — a stale status, a symbol that is not
where the brief said, a fence that collided with a real consumer, an instrument
too narrow for the subject — **replace the refuted claim in the task record
before the next dispatch.** A brief that still carries the old claim re-infects
the next agent with the same defect, and an unedited task record is read as
current truth by everyone downstream:

```text
weft tasks update --task-id <id> --update-fields '{"description": "..."}'
```

Through the MCP tool the same call is `tasks action=update task_id=<id>
update_fields={"description": "..."}`. Then **re-deliver the correction to the
builder with its measurement** — what was claimed, what you observed, the command
or file that showed it, at which revision — rather than a bare "that was wrong".
An agent that gets the measurement can check your replacement; one that gets only
the verdict has to trust it.

## Verification Discipline

Before running `tasks action=complete`, run the AC command(s) yourself
and capture output. "The subagent said it passes" is not evidence —
the AC command output is. If the AC has multiple commands, run all of
them.

Do not complete from memory. Read the task's `acceptance_criteria`
field via `tasks action=get` if you cannot recall the exact
conditions.
