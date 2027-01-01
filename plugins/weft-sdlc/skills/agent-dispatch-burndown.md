---
name: agent-dispatch-burndown
description: >-
  Use when coordinating implementation by dispatching local, remote, or
  managed agents against weft release tasks. Triggers on phrases like
  "burn down the release", "dispatch agents", "spawn parallel agents",
  "implement these tasks", "fan out the work", or any request to
  coordinate phase-4 implementation work.
---

# Agent Dispatch Burndown

Use this skill when implementation work is ready and tasks will be
claimed by you or dispatched to other agents.

The manual claim and completion steps below apply to solo work and direct agent
handoffs. For runner-managed dispatch, use **Managed Workers** below; the worker
owns stage advancement and terminal reporting.

## Trigger Phrases

Invoke this skill for:

- "burn down the release"
- "dispatch agents"
- "spawn parallel agents"
- "implement these tasks"
- "fan out the work"
- "coordinate the implementation"

## Read The Process Docs First

Before dispatching, run both:

```text
weft docs get --topic agent-supervision
weft docs get --topic agent-onboarding
```

`agent-supervision` is your side of the job: the spawning template,
parallel-dispatch fencing, and the dispatch-side failure modes. Read
`agent-onboarding` § "Step 3: Orient Yourself to the Codebase" as
well — not because you will follow it, but because REQUIRING it is
your job, and you cannot require what you have not read.

Both are required context. If either conflicts with your usual
delegation pattern, the doc wins.

## Size The Work Before You Dispatch

When the demand arrives as an external ticket (GitHub Issues, Linear, or Jira),
size it before dispatching anything. One ticket is one of three plan sizes:

- **One release:** a single independently deployable increment; dispatch its
  tasks from that release. Example: a bound bug ticket becomes one release with
  one dispatchable task.
- **A release train:** an arc of releases too large for one reviewable
  increment, deploying from the same checkout. Dispatch each release after the
  previous one, or fan out independent releases in the train. Example: a
  multi-provider feature becomes one release per provider.
- **A one-off job:** work with no release plan: a one-off probe, backfill, or
  small change that is not reviewed and deployed as a release. Example: a
  one-off probe or backfill.

Plan size and execution are separate choices. A one-off job or a release task
can run through foreground ad hoc dispatch (`weft tasks dispatch --placement
adhoc`), pool placement, or the user's own agent. Do not choose ad hoc merely
because the plan is small; choose execution after sizing. For an ad hoc run,
apply the engine decision in `weft docs get --topic release-planning` § "Choose
An Engine For Ad Hoc Dispatch" and run the checklist in § "Before Your First Ad
Hoc Run".

Whichever size you choose, link the weft work back to the ticket with a release
label, `ticket:<system>:<id>` — for example `ticket:github:owner/repo#123` or
`ticket:linear:ABC-123` — on every release in the plan. For a taskless one-off
job, include the ticket reference in the prompt. Find a ticket's releases with:

```text
weft releases list --label "ticket:github:owner/repo#123"
```

The rules are in `weft docs get --topic release-planning` § "Where Weft Fits"
and § "Plan Size And Execution Are Separate".

## Dispatch Ad Hoc by Default

Read `weft tasks dispatch --help` before sending a prompt. Prefer foreground
`--placement adhoc` to run a task: it runs the selected workflow once on a
provisioned checkout, needs no worker registration or running daemon, and
retains the result on a local branch. Choose `--placement pool` instead when
many queued tasks should be drained by long-lived workers, or for push-based
remote execution; local worker queues and cloud dispatch require separate
setup. Use a manual lane — you or another agent does the work directly and
records completion — for work no engine should run, or an operator-only step.
Keep the release burndown steps below for release work. Ad hoc dispatch has no
detached mode: it always runs in the foreground.

Before recommending ad hoc, check the engines the user actually has installed
and logged in, then apply `weft docs get --topic release-planning` § "Choose An
Engine For Ad Hoc Dispatch". Before the first ad hoc run, run the prerequisites
checklist in § "Before Your First Ad Hoc Run".

Enroll authority once for the checkout, then dispatch a stored task from a Git
checkout with a committed baseline and an installed, authenticated engine CLI:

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

The engine runs in a separate provisioned checkout. The result lands on a local
branch `weft/lease/<id>` in the source repository. Runs never push. Inspect the
branch, run the gates, then merge or cherry-pick it through the normal review
path. A taskless prompt is also possible:

```sh
weft tasks dispatch --placement adhoc --prompt "Write a short repository layout summary in layout-notes.md" --executor codex --root "$PWD"
```

Pass a quoted string to `--prompt` and use `--model` for an available model if
needed. A weaker, cheaper model is a fair trade that buys a heavier review; see
`weft docs get --topic agent-supervision` § Verification burden follows executor
strength. The executor timeout is set in `daemon.yaml`. Read
`weft docs get --topic executor-adapters` for engine readiness and the
foreground result fields.

Save the run ID from `run=`, plus the result repository, branch, base and head
when reported. Read the final `outcome=` value against the exit table in dispatch
help. For a retained engine failure, read `weft run --help`, then run
`weft run inspect --run-id "$run_id"` from the source checkout using the saved
ID. Review the returned diff and rerun relevant checks independently. Verify
task status and gate verdicts separately from the run outcome.

When a run escalates, `weft workspace recovery-list --root <checkout>` lists
retained workspaces and read-only recovery guidance; `weft adhoc recover-binding`
audits and settles one retained task binding. Never edit runtime authority files
by hand.

### The private ad hoc store

Ad hoc dispatch always provisions a private Git store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote destinations under cooperative
execution; it provides no network confinement. Runs never push, and the result
still lands on a local branch `weft/lease/<id>` in the source repository. See
[ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.

## Required Check: The Parent Release Is in_progress

Before every claim and every dispatch, read the parent release as it stands now:

```text
releases action=get id="<release_id>"
```

Dispatch only when its status is `in_progress`. If it is `planned`, or any
other status, stop: do not claim and do not dispatch. This includes
design-required tasks. Claiming a `needs_design` task starts work (the design
is the executor's first action), and that claim has not always passed through a
checked transition, so read the release yourself rather than relying on a
precondition to refuse it.

Starting a release is a planning decision, not a way to unblock a dispatch.
Move a release to `in_progress` only when you were asked to start that release:

```text
releases action=update id="<release_id>" status=in_progress
```

Where the `release_in_progress` precondition refuses a claim, do not work
around it.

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

Complete this before spawning any agent. The brief is a set of claims; a
premise you did not check is one the executor has to refute, and refutations
arrive long after the dispatch. They cluster into stale state, a wrong file or
symbol, a fence that conflicted with real consumers, and an instrument too
narrow for the subject.

1. **Re-read the task, its dependencies and its release — state now, not as
   remembered.** A status, an owner or a dependency edge may have moved since
   your last look.
2. **Locate each named file and symbol in the target checkout at a recorded
   revision.** Record the commit SHA. "The symbol is in `foo.go`" is a claim
   about a revision; the SHA is what separates a moved symbol from a wrong one.
3. **Derive the fence from a consumer search, not from the task text** — see
   Fence derivation below.
4. **Mark every load-bearing claim observed, inferred or unverified.**
   *Observed* — you ran a command or read the file. *Inferred* — it follows from
   something observed, unchecked. *Unverified* — you are repeating it. Send the
   labels with the brief.

Do not dispatch while a load-bearing claim is unverified. Say so in the brief
rather than laundering it as fact.

## Claim Before Work — and the claimant is whoever does the work

The lifecycle invariant (cross-reference `coordinator-task-discipline`):

```text
claim -> work -> verify -> complete
```

Every task is claimed BEFORE work starts, and **the head that will author
the design is the head that claims it**. Work you do yourself: you claim
it. Work you dispatch to a subagent or external executor: **the executor
claims its own task as its first action, and you do not claim it on the
executor's behalf.** ADR 0001 Amendment 4 decides this.

A pre-claim taken on a dispatched executor's behalf is not merely untidy
bookkeeping. The claim-time authorship check compares the approved
design's author against the claimant, and a claim taken before any design
exists returns `NOT_APPLICABLE` — nothing to compare. That check runs
only on the claim path, so if the executor then designs under your
standing claim and nobody re-claims, it never runs again: the guarantee
is not refused, it is never evaluated. Claiming on the executor's behalf
does not fail the check, it removes its subject.

Do not spawn first and lose track either. Dispatch and claim are one
step: the executor's first action is its claim, and you verify the claim
landed (`tasks action=get`) rather than taking its word for it.

If you have already pre-claimed and no approved design exists yet, hand
the task over and let the executor claim. If an approved design already
exists under a different author, the handoff is an audited waiver
(`design_cleared_by` / `design_cleared_reason` carried with the claim),
never a silent re-claim.

## Dispatch Prompt Requirements

Every spawned agent prompt MUST include:

- `task_id` (one per agent unless explicitly broader)
- release context (release name, what's already shipped)
- the parent release check: the release id and the status you read with
  `releases action=get` immediately before dispatch, which must be
  `in_progress` (see "Required Check: The Parent Release Is in_progress")
- the task's acceptance criteria, verbatim
- scope boundaries (what files/packages, what NOT to touch)
- **weft's own process docs** to read first (`weft docs get --topic ...`) —
  how the workflow, the gates and the lifecycle behave
- **the REPOSITORY's orientation, as a PRECONDITION rather than a
  reading list.** The prompt MUST require the agent to complete
  `agent-onboarding` § "Step 3: Orient Yourself to the Codebase"
  before its first edit, and MUST name this repo's instances of the
  three artifacts that step asks for: the architecture or layering
  document, the nearest package-level context document, the decision
  records. Naming weft's docs is not naming the repo's — an agent
  given only `weft docs get --topic ...` learns how weft works and never
  learns where this codebase's boundaries are, which is the failure
  this bullet exists to close. Point at the step for the rules; do
  not restate them in the prompt.
- a **premise record**: the recorded revision, each named file/symbol located there, the consumers found, and each load-bearing claim labelled observed, inferred or unverified — see `agent-supervision` § "Pre-dispatch premise check". An executor must be able to validate the fence before its first mutation, which it cannot do from a brief that has none.
- an explicit invitation to correct your premises — see
  `agent-supervision` § "Spawning Template", item 7
- expected evidence shape (PR URL, test command output, etc.)
- explicit instruction not to revert unrelated work
- **design-as-primer**: if the task is `needs_design`, the spawn
  prompt MUST instruct the SAME agent to do design → review → iterate
  → implement as one package. Claim/dispatch comes first because
  `needs_design` is a claimable state whose executor action IS design
  — the claimed session CONTAINS the design work. The agent must not
  write implementation code until the design is APPROVED. Obtain independent approval
  of the current revision through the active review provider. If weft-local is
  the active review provider, see
  `weft docs get --topic weft-local:design-attestation` for the local procedure.

  Managed design runs park at the workflow's round limit or when consecutive
  reviews return the same identified findings. Inspect the blocking decision with
  `weft decisions list --view requests --state pending --project-id <pid> --task-id <tid>`.
  Check the reviewed reference, round count and open findings. Follow the
  parked run procedure in `agent-supervision`.

  Do NOT spawn
  one agent for design and a different agent for implementation. Do
  NOT let the design agent sub-delegate code writing to a spawned
  subagent or external executor. If implementation is delegated, the
  primer is delegated: whoever writes the code must also claim the
  task, write the design, and carry it through review. An executor
  invoked through `clink` is not exempt as a tool; its separate context
  window is a different head. The rule follows where code is written,
  not how many top-level agents the coordinator spawned. The design is
  a context primer — writing it builds the understanding the
  implementation depends on, and a second agent reading only the
  approved design loses the constraints that lived in the first
  agent's mental model during review. Enforcement does NOT check
  attachment timestamps: under weft-local, the claim-time prerequisite
  policy governs admission, and starting implementation requires an
  approved design when one is required. Nothing verifies that a primer
  was attached before the work session began. If the active provider checks
  design provenance at completion, an approved design or audited clearance
  must cover the latest recorded `needs_design` origin.
  See `weft docs get --topic agent-workflow-gates` for exactly what is and
  is not enforced, and `weft docs get --topic design-documents` ("Design
  Is Context Primer") for the authoring contract.

- **when the handoff is genuine, RECORD it — do not silently re-claim.**
  The rule above is a prohibition, and a prohibition with no sanctioned
  exception is one an operator eventually breaks quietly. The original
  agent does sometimes disappear — crashed, timed out, reassigned — and
  ADR 0001 anticipates exactly that. The sanctioned route is an AUDITED
  WAIVER supplied at claim time, with BOTH halves together:

  For a stored task with a provider supporting `daemon:adhoc-claim-v1`,
  let the run claim it. Check `authorship.outcome` in the dispatch result.
  An older provider reports `authorship_status=unavailable` on ordinary
  dispatch and requires an upgrade for a handoff.

      weft tasks dispatch --task-id <id> --placement adhoc \
        --design-cleared-by <who-authorised> \
        --design-cleared-reason "<why the author cannot continue>"

  For an executor claiming directly outside dispatch:

      weft tasks claim --task-id <id> --agent-id <new-agent> \
        --design-cleared-by <who-authorised> \
        --design-cleared-reason "<why the author cannot continue>"

  Through the MCP tool the same pair is `tasks action=claim task_id=<id>
  agent_id=<new-agent> design_cleared_by=<who> design_cleared_reason="<why>"`.
  Both plugins refuse a half-filled pair, so one field alone is an error
  rather than a weaker waiver. The waiver authorises exactly ONE claim —
  it travels with that action and is not stored as standing permission —
  and it lands on the task's status row, so `tasks action=list_status_history`
  shows who authorised the handoff and why. It CANNOT launder a design
  whose author was never recorded: that case reports UNDETERMINED and is
  admitted on its own terms, without a handoff record being written.

  The waiver's actor is recorded as the caller typed it; nothing verifies
  it. An agent must not name the operator in `--design-cleared-by` unless
  the operator approved that exact waiver.

  What happens WITHOUT a waiver depends on one operator setting. By
  default the mismatch is classified and ADMITTED, and the claim response
  carries `authorship.outcome=MISMATCH` with the reason — visible at the
  default log level, so a coordinator who reads the response sees it.
  Where `authorship.claim_enforcement` is set true, the same claim is
  REFUSED, naming the design's author, the claimant, and this remedy.
  Both plugins read that one setting and are pinned to one shared
  conformance table, so the answer does not differ by deployment.

Each dispatched agent owns exactly one task unless the user
explicitly requests broader assignment AND task dependencies permit
it.

## Ownership Map (tracked checklist)

**Create one tracked checklist item in whatever task tool your harness
provides** per dispatched task, with format:

```text
<agent_id> -> <task_id> -> <expected files/evidence> -> <status>
```

Update the status as agents return. Do not run `tasks
action=complete` from memory — read the tracked checklist item, run the
verification, then check off the todo and complete the task.

## Parallel Discipline

For parallel dispatch:

1. Run `tasks list project_id="<project_id>" filter.release_id=...` to identify candidates.
2. Claims in `weft-local` skip dependency checks.
   Before dispatching implementation, run `tasks list_deps task_id=<task_id> direction=blocked_by`
   and use `tasks get` to verify each blocker is `completed`.
3. Do NOT claim the tasks yourself. Each agent claims its own task as
   its first action; a coordinator pre-claim removes the authorship
   check's subject (see "Claim Before Work" above).
4. Declare the FENCE MAP: for each agent, the files or directories it
   owns AND any single-holder resource it needs. Disjoint file sets
   alone do not make two agents safe. `agent-supervision` §
   "Dispatching Agents in Parallel" asks what ELSE can execute
   against the resource — for example, a CI trigger or merge, rather
   than only a command run by an agent — and gives the fence-release
   rule. Derive each fence with **Fence derivation** below, which
   runs the consumer search; a fence copied from the task text is
   the task author's assumption, not a measurement. No agent is
   spawned before its fences are declared.
5. Spawn agents only after the fence map is declared, instructing each
   to claim its own `task_id` first. Then read each task back
   (`tasks action=get`) and confirm the claim landed under the agent's
   own `agent_id` before you treat it as owned.
6. Create the tracked ownership checklist (see above).
7. Verify each returned task against its AC by running the AC
   command(s) yourself.
8. Run `tasks action=complete` only after AC evidence is captured.

### Fence derivation

The fence is derived from an **importer/consumer search** of each symbol the
task names, at the **recorded revision** — never from the task text. For each
named symbol, search the module for its importers and callers and **list the
consumers you found**. A symbol is rarely used only where the task says it is;
the consumers you find are the fence, and the ones you skip are the ones that
collide.

### The fence map covers correctness. Count the throughput too.

A fence map keeps agents from corrupting each other; throughput also
depends on what N agents COST. When a repository's pre-push or pre-merge
gate is both EXPENSIVE and SERIALIZED, it is a single-holder resource:
N agents queue for N gate runs, so the wave spends N × the gate's
duration on that resource instead of running those gates in parallel.

Use the gate's recorded cost and resource scope when planning the wave.
A user-wide or machine-wide lock, or a remote queue with one worker,
can serialize otherwise independent branches. The tell is a lock whose
KEY is broader than its SUBJECT: its scope groups unrelated callers
together even though the hazard it protects is local to each checkout.

For an expensive AND serialized gate, prefer INTEGRATE-THEN-VERIFY:
agents commit and hand back branches; the coordinator merges them into
one integration branch, runs the full gate ONCE on the combined result,
and pushes once after it passes. This replaces N full-gate runs with
one full-gate run; the gate's scope stays intact.

⛔ Do NOT substitute a reduced-scope "fast" or "lite" gate that agents
run instead of the real gate. This shortcut is unrecoverable where
pre-merge CI does not independently re-run the full gate: the local
gate is the ONLY signal, so whatever it waves through is permanent.

⚠️ Integrate-then-verify loses per-branch attribution: a failure names
a file, not an agent. State that trade when choosing it. Prefer
per-agent gating when the gate is cheap or genuinely parallel. A blanket
integrate-then-verify rule would be wrong where PR CI is independent
and per-agent pushes give better attribution.

If any claim fails, do not dispatch that task. Run `tasks
action=release` on already-claimed tasks if you need to abandon the
batch, then fix the blocker or shrink the batch.

### Throughput per resumed round

Design-as-primer keeps one author session on a task, so a large task is
resumed round after round in the same context. That session can keep
consuming input while its useful output quietly collapses. Watch for it:

- **Record each resumed round's concrete output** — commits landed and
  acceptance items wired — **and the session's cumulative input tokens**,
  in the round's progress log or your tracked checklist. A round you did
  not record is a round you cannot compare.
- **Scope each round to one item per round**, and tell the author to
  **commit after each group** of related changes. A round handed several
  items at once is the shape in which output collapsed; a one-item round
  kept producing commits.
- Apply the **throughput tripwire** in `weft docs get --topic
  agent-supervision` § "Dispatch-Side Failure Modes". It states the
  trigger and the default token ceiling; do not keep a private copy of
  either. When it trips, stop resuming the session, then split the task
  or hand it off to a fresh context as that entry describes.

## Verification Loop

On agent return, run the task's AC commands yourself or inspect
equivalent objective evidence. The agent's "I think it works" is not
evidence — the AC command output is.

When a task changes a shared contract such as a gate's semantics, a schema,
a wire type, or a served doc, expand the scoped verification. At hand-back,
run checks for the consumers found by the [Fence derivation](#fence-derivation)
consumer search. Run at least `make verify-generated` and the e2e packages
those consumers live in.

Your own instruments need the same scepticism as the agent's report.
Before you trust a probe you ran yourself, read `agent-supervision` §
"Dispatch-Side Failure Modes" — its first entry is the one that turns
a confident wrong answer back into a question.

If AC fails, send the task back or fix it locally, then re-run AC.
Repeat until the task's acceptance criteria pass.

Before completing, read the task back: the task must be in its checked work
state (`in_progress` on the stock workflow), entered by whoever holds the claim
when the work started, with `tasks action=update task_id="<task_id>"
agent_id="<id>" status=in_progress`. Completing straight from `claimed` is
refused with `release_check_required`.

Only then run:

```text
tasks action=complete task_id="<task_id>" agent_id="<id>" summary="<evidence>"
```

## Keep The Release Reviewable

The release's deploy gate needs one complete review of every related
file at once (see `plan-breakdown` § "Size Each Release For One
Review"). Watch that scope while work merges, not only at deploy time.
After each merge, compare the cumulative release diff —
`git diff <base> HEAD | wc -c` and the changed file count — against the limits
named in your review provider's most recent size report or refusal:

```text
git diff <base> HEAD | wc -c
git diff --name-only <base> HEAD | wc -l
```

Use the commit just before the release's first PR as `<base>`. Take the
provider's limits from the provider's most recent size report or refusal, never
from a copied number; an `INCOMPLETE` result names the files it covered and the
ones it did not. Do not count on the provider splitting an oversized release
review unless its docs say it does. If the deploy review will use a
`release_range`, a range-scoped review counts every first-parent commit in its
window, including interleaved commits from other releases, so other work merged
in the same window counts toward the size too.

Move the remaining unstarted tasks to a follow-up release with an explicit
dependency before crossing them, and say so in both release descriptions.
Moving tasks is cheap during burndown; at deploy the only options left are an
incomplete review or an operator bypass.

Split a release before its tasks merge. Never move a completed (merged) task
between releases: change evidence is bound to the release named at review time
and cannot be renewed after main passes the squash. If a merged release is too
big, keep its tasks together and bring the size decision to the operator.

Avoid adding tasks to an in-progress release: add one only when the work is
critical, and only with explicit operator approval of that specific addition.
Triage discovered work per `weft docs get --topic release-planning` § "Work
Discovered Mid-Release".

## Managed Workers

<!-- weft:generated id=dispatch-burndown-skill -->
CLI command

```text
weft tasks dispatch [task-id]
```

Supply the task argument or a prompt.

| CLI flag | Type | Default | Purpose |
| --- | --- | --- | --- |
| `--admission-key` | string | — | producer admission key (generated when omitted; returned with run identity) |
| `--commit-identity` | string | — | ad hoc Git author and committer as Name <email>, overriding managed.commit_identity for this run |
| `--design-cleared-by` | string | — | who authorised this stored task handoff (adhoc only, requires --design-cleared-reason) |
| `--design-cleared-reason` | string | — | why the design author cannot continue (adhoc only, requires --design-cleared-by) |
| `--executor` | string | — | executor selected for the run. Required for push-based remote execution. For local pool and ad hoc dispatch, an explicit executor wins; otherwise daemon.yaml default_executor selects a registered executor (refusing if unavailable), or, without a default, exactly one automatic inventory executor is selected and zero or several require an executor. |
| `--fix-base` | string | — | unmerged local retained result ref for this task (requires --fix-feedback-file) |
| `--fix-feedback-file` | string | — | UTF-8 reviewer feedback file, up to 64 KiB (requires --fix-base) |
| `--force` | bool | `false` | apply force to stored-task prerequisite policy after workflow resolution; skip automatic selection for taskless ad hoc prompts |
| `--id` | string | — | alias for --task-id |
| `--image-selection` | string | — | optional image reference for a named placement |
| `--model` | string | — | model override; omitted uses the selected engine default |
| `--output-format` | string | `text` | ad hoc output format: text or one final json object |
| `--placement` | string | `pool` | pool, adhoc, or a registered placement name |
| `--project-id` | string | — | project for a pool prompt dispatch |
| `--prompt` | string | — | freeform input instead of task-id; adhoc stays taskless, pool requires --project-id |
| `--prompt-file` | string | — | read the prompt from PATH, or from stdin with -; adhoc only, mutually exclusive with --prompt |
| `--provider-options` | string | — | opaque per-dispatch options forwarded to the dispatch provider, as a JSON object of string values |
| `--root` | string | — | source root for adhoc managed provisioning; executor directory for pool |
| `--stage-range` | string | — | adhoc task workflow range ENTRY..END; stops on arrival with outcome=range_completed |
| `--target` | string | — | Dispatch target. Omit to use the active queue, or use remote for push-based remote execution with workspace upload. |
| `--target-root` | string | — | route to a worker bound to a different project directory (requires worker.allow_cross_directory) |
| `--task-id` | string | — | task id to dispatch (alternative to the positional task-id) |
| `--timeout` | string | — | wall-clock deadline for the whole adhoc run across stages, attempts and gates (positive duration, e.g. 45m). Stage and executor limits still apply per attempt. Cleanup may finish later. |
| `--workflow` | string | — | workflow process name; stored tasks require a resolved workflow |

MCP tool call

```json
{"name": "daemon", "arguments": {"action": "enqueue"}}
```

Use `task_id` for a task or `prompt` for a taskless ad hoc request or a pool prompt.

| MCP parameter | Type | Values | Default |
| --- | --- | --- | --- |
| `placement` | string | — | `pool` |
| `commit_identity` | string | — | — |
| `image_selection` | string | — | — |
| `task_id` | string | — | — |
| `prompt` | string | — | — |
| `project_id` | string | — | — |
| `root` | string | — | — |
| `executor` | string | — | — |
| `model` | string | — | — |
| `workflow` | string | — | — |
| `force` | boolean | — | — |
| `target_root` | string | — | — |
| `target` | string | — | — |
| `admission_key` | string | — | — |
| `provider_options` | string | — | — |

Stored tasks require a resolved workflow in both placements. Supply a workflow
name or configure the project's active workflow file or process name. Dispatch
refuses with dispatch_workflow_required when none resolves. Force reaches
stored-task prerequisite policy after workflow resolution. Taskless ad hoc
prompts keep their automatic-selection override.

Pool placement returns queue acceptance. A pool prompt without a task needs a
project. Ad hoc placement waits for a terminal outcome from a separate
per-lease workspace. An ad hoc prompt without a task ID creates no task.
For an MCP ad hoc call, the source root must match the session project.
MCP also accepts a task ID with a prompt for callers using that existing
task-backed request shape.

Both placements use the executing host's named executor environment profile. Set `env_allowlist` in the daemon configuration to replace the adapter's inherited defaults.
<!-- /weft:generated id=dispatch-burndown-skill -->

Use the managed runner for claim and completion.

Both placements use the runner's gates and finalizer. The worker owns stage
advancement and terminal reporting; the engine supplies its stage result. Track
run outcomes and inspect evidence as coordinator, but do not manually complete
around a refused or pending gate. This differs from a direct subagent handoff,
where the coordinator records verified completion. Follow the selected provider's
capabilities and refusal recovery; a skill or next-action hint grants no authority.

## Completion Rule

For managed runs, read the runner outcome and task state; the manual completion
command above is not their terminal-reporting path.

Before declaring the batch done, walk the tracked ownership checklist.
Confirm every item is one of:

- `completed` (with evidence summary captured),
- `blocked` (with reason filed as a follow-up task), or
- `released` (with `tasks action=release` command run and rationale).

No item may remain in `claimed` or `in_progress` state when the batch
is declared complete.
