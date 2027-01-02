# Release Planning

Break work into releases with clear scope, proper sequencing, and measurable outcomes.

## Where Weft Fits

Weft sits below your team tracker. A ticket in GitHub Issues, Linear, or Jira
carries the feature, its benefit and team triage; **one ticket becomes one weft
release** (or, for a large ticket, an epic the agent breaks down). The release's
tasks, their ordering, acceptance criteria, gates and evidence stay with the
people and agents doing the work, and task-level ordering and WSJF live inside
that plan rather than in the tracker. Do not import tickets as tasks and do not
export weft tasks as tickets: there is no tracker sync, and the two systems hold
different things.

### Size The Ticket First

Before planning, size the ticket. One ticket is one of three plan sizes, and the
size decides whether the work has a release record:

- **One release:** a single independently deployable increment. Create one
  release and split the ticket's acceptance criteria into ordered tasks. Example:
  a bug ticket for a login redirect becomes one release whose tasks are
  reproduce, fix, and add a regression test.
- **A release train:** an arc of releases that deploy from the same checkout and
  share a `train:` label. Every release in the train carries the ticket label.
  Example: a ticket for "support OAuth providers" becomes one release per
  provider.
- **A one-off job:** work with no release plan: a one-off probe, backfill, or
  small change that is not reviewed and deployed as a release. Carry the ticket
  string in the task description or prompt. Example: a one-off data backfill.

Plan size and execution are separate choices. A one-off job can run through ad
hoc dispatch, a pool worker, or the user's own agent; a release task can also be
dispatched ad hoc. Choose the plan size here and the execution path separately,
as "Plan Size And Execution Are Separate" below describes.

### Link The Work Back To Its Ticket

Attach the ticket to weft work with a **release label** of the form
`ticket:<system>:<id>`:

| Ticket | Label |
|--------|-------|
| GitHub Issues `owner/repo#123` | `ticket:github:owner/repo#123` |
| Linear `ABC-123` | `ticket:linear:ABC-123` |

For a single release, put the label on that release alongside its `repo:` label:

```
{{invoke "releases" "create" "project_id" "\"<project_id>\"" "name" "\"<release name>\"" "labels" "\"ticket:linear:ABC-123,repo:<repo>\""}}
```

For a train, every release carries the same `ticket:` label next to its `train:`
label, so the whole arc is visible from the ticket:

```
{{invoke "releases" "create" "project_id" "\"<project_id>\"" "name" "\"<release name>\"" "labels" "\"ticket:github:owner/repo#123,train:<train>,repo:<repo>\""}}
```

An ad hoc job has no release, so carry the same string in its task description:

```
{{invoke "tasks" "create" "project_id" "\"<project_id>\"" "name" "\"<task>\"" "description" "\"ticket:github:owner/repo#123 — <what the ticket asks for>\"" "acceptance_criteria" "\"<objective evidence>\""}}
```

Find the weft work a ticket produced by filtering releases on its label:

```
weft releases list --label "ticket:linear:ABC-123"
```

`label` is exact-match on a single label; a `has_more=true` listing is
incomplete, so narrow by label rather than paging. See "Finding a release by
label" below.

## Plan Size And Execution Are Separate

Plan size decides whether the work has a release record and a release
review/deploy path: one release, a release train, or a one-off job. Execution
decides who runs the work and how its result is recorded. The two choices are
independent:

- **Foreground ad hoc dispatch** (`weft tasks dispatch --placement adhoc`) runs
  a stored task or taskless prompt once through Weft's runner, gates, and
  finalizer, needs no worker or running daemon, and retains the result on a local
  branch. Use it when the result can wait in the foreground and you want Weft's
  gates and evidence.
- **Pool placement** (`--placement pool`) queues work to long-lived workers,
  for many queued tasks or push-based remote execution.
- **The user's own agent or a manual lane** does the work directly and records
  completion; use it for work no engine should run, an operator-only step, or
  when the user already has a capable agent session and wants no separate
  execution.

A one-off job can use ad hoc dispatch, pool placement, or the user's own agent.
A release task can also be dispatched ad hoc. Plan size alone never selects the
execution path.

### Choose An Engine For Ad Hoc Dispatch

When the user's agent is deciding whether to recommend ad hoc dispatch, judge its
value by the engines the user actually has, not by plan size. The built-in
adapters are `claude`, `codex`, `pi`, and `opencode`. Before recommending an
engine, check what the user has installed and logged in:

```sh
for engine in claude codex pi opencode; do command -v "$engine"; done
claude auth status      # exit 0 with "loggedIn": true
codex login status      # exit 0
```

`pi` and `opencode` have no login-status command; confirm their provider login
with the engine's own configuration or CLI. Do not recommend an engine the user
has not installed and authenticated, and do not choose a model for them. See
`weft docs get --topic executor-adapters` for readiness probes and adapter
details.

Three engine cases, with their value and cost:

- **The orchestrating agent's own engine is the only one installed.** Value:
  Weft runs the work through its runner, gates, and evidence and retains a local
  result branch, without manual subagent claim/complete bookkeeping. Cost: it
  saves no orchestrator tokens over doing the work in session, and the user's
  subscription terms may forbid headless or programmatic use; tell the user to
  check their plan and terms before using it this way.
- **A different headless engine is installed and logged in.** Value: it saves
  the orchestrator's tokens and context while Weft supplies the workflow, gates,
  and evidence. Cost: the engine CLI and a supported model must be set up and
  authenticated, and its result still needs review and verification; confirm
  the user's plan permits that use.
- **A multi-provider engine (`pi` or `opencode`) with low-cost models is
  installed.** Value: the strongest cost case, because a cheap model handles the
  bounded work while the orchestrator keeps its context. Cost: provider and
  model setup is on the user, `pi` and `opencode` are built-in adapters that are
  not all live-verified (see `executor-adapters`), and a cheaper executor buys a
  heavier review. Pair it with `agent-supervision` § "Verification burden
  follows executor strength": the reviewer must re-derive the executor's
  negative claims and rerun the acceptance checks.

### Before Your First Ad Hoc Run

Run each check that applies before the first ad hoc dispatch. The ad hoc trial
friction logs observed each item here as a prerequisite or friction point.

| Prerequisite | Check |
| --- | --- |
| Weft binary and intended provider | `weft --version`, `weft plugin list`, `weft auth status`. If an installed plugin supersedes bundled `weft-local`, disable it per project with `weft config set plugins_disabled '["<plugin>"]'`, then confirm with `weft auth status`. |
| Initialized project and a resolved workflow | `weft workflow show >/dev/null && echo workflow-ok` (run `weft init` first if needed). A stored task requires a resolved workflow; a taskless prompt uses the active workflow when one exists. |
| Engine CLI installed and registered | `command -v <engine>` for a built-in adapter (`claude`, `codex`, `pi`, `opencode`). If the executable name differs from the adapter, register it with `weft init add-executor <name> --adapter <adapter> --binary <absolute-path>`, then check `.weft/daemon.yaml` with `grep -nE 'adapter:\|binary_path:' .weft/daemon.yaml`. |
| Engine logged in and authenticated | `claude auth status` or `codex login status`; for `pi` and `opencode`, check the engine's own provider login or config because they have no login-status command. |
| A model selected for a native-session adapter (`codex` or `pi`) | `weft tasks dispatch --help` (for `--model`); check configured defaults with `grep -n 'model:' .weft/daemon.yaml` and `weft workflow show \| grep -n 'model:'`; pass `--model <model>` supported by the user's account. |
| A committed, clean baseline in the source checkout | `git rev-parse HEAD` and `git status --porcelain` (empty output). Ad hoc dispatch provisions a private store, so no separate mirror clone is needed ([ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md)); hosts older than the first weft release containing it still need the historical quiet-mirror setup. |
| Repository Git hooks installed and caches writable inside the engine sandbox | `test -x "$(git rev-parse --git-path hooks/pre-commit)"` (or the repository's hook-install command, such as `make hooks`); check `go env GOCACHE` and `printf '%s\n' "${GOCACHE:-}" "${GOLANGCI_LINT_CACHE:-}"`, pointing caches at `TMPDIR` or an allowlisted path if the engine's sandbox denies the default. |
| Task prerequisites and acceptance commands | `command -v <tool>` for every tool the task names, and run each acceptance command (`<acceptance-command>`) before dispatch. |
| Ad hoc issuer authority enrolled | `weft adhoc enroll --root <absolute-existing-checkout>` and verify with `weft adhoc enroll --root <checkout> --json`. A storage provider may require its own issuer enrollment; `weft auth status` names the active provider. |
| A stored task ready for a managed run | `weft tasks get --task-id <task-id>`, `weft releases get --release-id <release-id>` (the parent release must be `in_progress`), and `weft workflow show >/dev/null`; the task should be unclaimed `todo` and the active storage provider must serve ad hoc task references (`weft auth status`). |

## Walking Skeleton First

Start every project with a walking skeleton release: the simplest possible end-to-end implementation that connects all architectural layers. Use real implementations, not mocks or stubs. The skeleton proves the architecture works before you add features on top of it.

Identify the minimal path through your system (e.g., one API endpoint that reads from a real database and returns a real response). Make that your first release.

## WSJF Prioritization

Score each work item using Weighted Shortest Job First (WSJF):

```
WSJF = (User Value + Time Criticality + Risk Reduction) / Job Size
```

Each factor is scored 1-10. Higher WSJF scores indicate higher priority. Use this to decide what goes into each release after the walking skeleton.

| Factor | What to assess |
|--------|---------------|
| User Value | Benefit to end users, or to the velocity of the people and agents doing the work |
| Time Criticality | Real cost of delay: a deadline, a blocked dependent, or an opportunity or cost that worsens while the work waits |
| Risk Reduction | A named uncertainty resolved or an observed failure prevented from recurring |
| Job Size | Estimated effort (1 = trivial, 10 = massive) |

### Where User Value Comes From

User Value has two sources:

- **End-user benefit**: something the people using the product can now do, or do
  better.
- **Team or agent velocity**: work that removes real friction for the people and
  agents building the product. Examples are faster gates, fewer flaky reruns,
  fewer manual coordinator steps, and fewer agent runs stalling on avoidable
  failures.

Velocity counts because a faster, less flaky workflow speeds up subsequent work.
Velocity work is scored on the same 1–10 User Value scale as feature work —
neither excluded from User Value nor automatically ranked ahead of features.

### Record The Driver And The Reason

Alongside the numeric factors (for example in the task description), record the
User Value **driver** — `user`, `velocity`, `both`, or `none` (when User Value
is `1` and priority comes from Time Criticality or Risk Reduction) — and a
one-line reason. A velocity claim must name an observed delay, rerun, or manual
step whose reduction you can measure or count; a `both` claim must name both the
end-user benefit and that velocity effect. "Improves robustness" or "adds
confidence" on its own is not a velocity claim.

### Counterweights For Eager Agents

Agents tend to overscore their own hardening and guard work, especially when Job
Size is small. Hold every factor to its floor (`1`) unless the evidence is real:

- **Risk Reduction**: speculative checks, guards, or hardening with no named
  uncertainty and no observed or reproduced failure score `1`.
- **Time Criticality**: a "high" or "critical" label is not a deadline, and
  ordinary ongoing benefit (including velocity) is already counted in User
  Value. Score `1` unless delay itself misses a deadline, blocks a dependent,
  or causes escalating loss.
- **User Value**: without end-user benefit or an observed, measurable velocity
  effect, User Value scores `1`.

### Worked Examples

- **Driver `user`**: export a report as CSV, which customers have asked for
  because they paste it into their own spreadsheets. Reason: "Users can take
  report data into their own tools without copying it by hand."
- **Driver `velocity`**: fix an intermittent test that fails about one gate run
  in ten and forces a rerun. Reason: "Removes roughly one rerun in every ten gate
  runs, so agents stop waiting on repeats."
- **Driver `both`**: make the dispatch command report why a run was refused, in
  place of a bare exit code. Reason: "Users can see why their run was refused,
  and agents stop spending an extra log-lookup step on every refusal."
- **Driver `none`**: migrate off an upstream API scheduled for removal next
  month. Reason: "No new user capability or velocity gain (User Value `1`);
  priority comes from the deprecation deadline in Time Criticality."

### Storing Scores In Weft-Local

With weft-local, a task's **first score**, on create or update, needs all four
factors plus `agent_id`. Later updates may change a single factor and supply
the scoring agent's ID. The task retains its other factors and records who
scored the resulting set and when. Use integers from 1 through 10.

```
{{invoke "tasks" "update" "task_id" "\"<task-id>\"" "wsjf_user_value" "8" "wsjf_time_criticality" "6" "wsjf_risk_reduction" "3" "wsjf_job_size" "4" "agent_id" "\"planner\""}}
{{invoke "tasks" "list" "release_id" "\"<release-id>\"" "order_by" "\"wsjf\""}}
```

The list orders by descending WSJF, then by task ID for ties. Unscored tasks
appear last. Task and release reads calculate the score to two decimal places
from the four saved factors. To remove a scorecard, update the task with
`clear_wsjf=true`.

### Suggest the next release

With weft-local, preview a roster across the backlog and all planned releases.

```
{{invoke "releases" "suggest" "project_id" "\"<project_id>\""}}
```

The proposal includes scored `todo` and `needs_design` tasks. It leaves every
assignment unchanged. The returned `cap` defaults to one below the release size
advisory. Override it with a positive `max_tasks` (CLI `--max-tasks`), counting
prerequisites too.

Read `suggested` in order. Each row shows the current `release_id` (empty for
backlog). Higher WSJF wins, with task ID breaking ties. A prerequisite appears
before its dependent, with `pulled_in_for` naming the task that brought it in.
If a group cannot fit, `blocked` reports `cap_exceeded` for the deferred group
and selection continues with smaller groups.

Check `unscored` for tasks to score. Only completed prerequisites are satisfied.
In `blocked`, inspect `blocked_by` for unavailable work
(`non_candidate_prerequisite`, `unscored_prerequisite` or `blocked_prerequisite`)
and `prerequisite_cycle` for circular dependencies. Check each premise before
using the proposal to create a release.

### Operator decisions

For unresolved scope, priority or release train choices, follow this procedure.
Search `{{invoke "knowledge" "search"}}` first. If no human decision applies,
use weft-local’s `{{invoke "decisions" "request"}}` with the project ID, options
and a recommendation in the question. Continue unblocked work. Use
`{{invoke "decisions" "await"}}` or `{{invoke "decisions" "list" "view" "requests" "state" "all" "project_id" "\"<project_id>\""}}`
to check the request. When the operator uses `{{invoke "decisions" "answer"}}`,
weft-local records the choice in knowledge automatically. Never write agent conclusions to
the KB. See `{{invoke "docs" "get" "topic" "agent-supervision"}}` § "Only decisions
that outlive the release belong in the knowledge base" for the record test, when
to use a request, and where one-off approvals go instead.

### Release Size

<!-- weft:generated id=release-planning-size -->
Aim for fewer than 20 tasks per release. Weft-local plan review reports an advisory for rosters at or above that threshold.
<!-- /weft:generated id=release-planning-size -->

The size check counts every assigned task, including completed and cancelled
tasks. Prioritize work by descending WSJF while respecting prerequisites.
Weft-local reviews tasks in newest-first creation order, breaking timestamp
ties by descending task ID. It reports WSJF inversions in that sequence and
identifies unscored tasks. Use the ranked `task_scores` on `releases get` to
choose what work to prioritize.

Filing discovered work straight into an in-progress release grows its reviewed
scope and pushes back deployment without the operator choosing that trade. A
small release stays reviewable and shippable. Prioritizing by WSJF helps get the
highest-value work done first if the release must be cut short.

How work enters and leaves a release is covered by "Work Discovered Mid-Release"
and "Planning From the Backlog" below.

### Release Size and Deploy-Review Cost

A release deploys only after one complete release-scoped code review. One
complete release review must cover the release at the deploy commit; approvals
from separate calls or themed groups do not combine on weft-local. A release's
size therefore sets its review cost. Task count does not predict review size:
the roster advisory above is not a review-size estimate. Size by the reviewed
diff instead, measuring the cumulative release diff with
`git diff <base> HEAD | wc -c` and its changed file count, and compare both
with the limits named in your review provider's most recent size report or
refusal. Take those limits from your own provider's report, never from a number
in this doc. A provider's INCOMPLETE result names the files it covered and the
ones it did not, which shows where its capacity ran out. This matches
plan-breakdown's rule: know your provider's limits from the provider, not from
the skill.

A range-scoped review counts every first-parent commit in its window,
including interleaved commits from other releases, not only the release's own
merged PRs. Re-measure the cumulative release diff after each merge and move
unstarted tasks to a follow-up release before crossing the provider's limits.

Split a release before its tasks merge. Never move a completed (merged) task
between releases: change evidence is bound to the release named at review time
and cannot be renewed after main passes the squash. If a merged release is too
big, keep its tasks together and bring the size decision to the operator
instead of splitting completed tasks across releases.

One release that kept absorbing work, about 84 tasks over three weeks, needed
about 60 review calls at deploy time; the cost was spent because nobody
measured it while the release was still small enough to split.

### Release Verification Is Proportionate

A release does not need its own end-to-end test. Each task's acceptance
criteria name the evidence that proves it, and the existing suites run in the
deploy gate. Plan a new assembled end-to-end scenario (a "capstone") only when
the behavior is observable only through the shipped binary across real process
boundaries, when its fixtures must be authored independently of the mapping
under test, or when it pins a claim that must survive an upgrade from an older
binary. Otherwise the check belongs in the package that owns the behavior, or in
a subtest of an existing end-to-end test. Every later gate run pays for each new
scenario, so their number should not grow by one per release.

## Release Sequencing

1. **Release 1**: Walking skeleton -- minimal end-to-end path with real implementations
2. **Release 2+**: Group remaining features by WSJF score and logical theme. High-WSJF items go first. Keep releases small enough to ship independently.

## Work Discovered Mid-Release

Avoid adding tasks to an in-progress release: add one only when the work is
critical, and only with explicit operator approval of that specific addition.
Approval is per addition because the operator, not the coordinator, owns the
scope-versus-date trade; every addition silently changes a reviewed plan's scope
and pushes the deploy back.

With weft-local, supply `release_addition_approved_by` and
`release_addition_reason` together on the individual task create or update.
Use `--release-addition-approved-by` and `--release-addition-reason` on the CLI.
The approval is recorded in the task's `list_status_history` for that action.
For an existing member, make ordinary edits without the pair. Move tasks into
an in-progress release one at a time so each addition has its own recorded approval.

Triage each discovery into the right slot:

- **Important** — a break fix, a critical security patch, or follow-on work a
  feature needs to deliver its value — goes into an upcoming release or a new one.
- **Otherwise** — it goes into the backlog.

Send important discovered work into an existing upcoming release in the same
train when one fits; otherwise create a new release carrying the same `train:`
and `repo:` labels, so it stays visible in the arc and deploys from the same
checkout:

```
{{invoke "releases" "create" "project_id" "\"<project_id>\"" "name" "\"<upcoming release>\"" "labels" "\"train:<train>,repo:<repo>\""}}
```

Then create the discovered task with the destination release's id as
`release_id`:

```
{{invoke "tasks" "create" "project_id" "\"<project_id>\"" "release_id" "\"<upcoming_release_id>\"" "name" "\"<discovered work>\"" "description" "\"<what was found and how it was triaged>\"" "acceptance_criteria" "\"<objective evidence>\""}}
```

Backlog work is filed the same way, with the backlog release's id as
`release_id`.

## Planning From the Backlog

During release planning, pull items in from the backlog to fill out a release
when appropriate, within the Release Size rule and in WSJF order.

Re-measure each candidate task's premise against current main before scoring it
or pulling it into a release. Use
`{{invoke "docs" "get" "topic" "\"agent-supervision\""}}`
§ "Pre-dispatch premise check" for the method. If the premise is stale, record
the commit or PR that fixed it on the task and leave the task out of the release.
Include the stale premise in that record.

The backlog is the project's designated backlog release — for example a planned
release labelled `phase:backlog`. Locate it by label, as "Finding a release by
label" describes:

```
{{invoke "releases" "list" "project_id" "\"<project_id>\"" "label" "\"phase:backlog\""}}
```

List the backlog release's tasks:

```
{{invoke "tasks" "list" "project_id" "\"<project_id>\"" "release_id" "\"<backlog_release_id>\""}}
```

Pull a chosen task into the planned release by updating its `release_id`:

```
{{invoke "tasks" "update" "task_id" "\"<task_id>\"" "update_fields" "{\"release_id\": \"<planned_release_id>\"}"}}
```

## Entity Hierarchy

Projects organize work through a four-level hierarchy:

```
Project -> Epic -> Journey -> Task
```

| Level | Purpose | Parent |
|-------|---------|--------|
| Project | Top-level container for all work | — |
| Epic | Large body of work (e.g., "User Authentication") | Project |
| Journey | User-facing workflow within an epic (e.g., "Login Flow") | Epic |
| Task | Concrete work item | Journey (optional) |

Tasks can optionally link to a journey via `journey_id`. When a task is created with a `journey_id`, the task's `epic_id` is automatically populated from the journey's parent epic. Tasks can also be created without a journey — they still belong to a project via `project_id`.

Releases cut across the hierarchy: tasks from different epics and journeys can be grouped into the same release via `release_id`.

## Process

### Step 1: Analyze requirements

Break down the project into discrete features. For each feature, estimate the four WSJF factors.

### Step 2: Identify the walking skeleton

Find the thinnest vertical slice that touches every layer of your system. This becomes release 1.

### Step 3: Score and group remaining features

Calculate WSJF for each feature. Group high-scoring features into releases that
respect the Release Size rule, ordered by WSJF.

### Step 4: Create the hierarchy

Create epics and journeys to organize work, then create releases:

```
{{invoke "epics" "create" "project_id" "\"<project_id>\"" "name" "\"User Authentication\""}}
{{invoke "journeys" "create" "epic_id" "\"<epic_id>\"" "name" "\"Login Flow\""}}
{{invoke "releases" "create" "project_id" "\"<project_id>\"" "name" "\"Walking Skeleton\"" "description" "\"Minimal end-to-end path\""}}
```

### Step 5: Create and assign tasks

Link tasks to journeys (and optionally releases) for full traceability:

```
{{invoke "tasks" "create" "project_id" "\"<project_id>\"" "journey_id" "\"<journey_id>\"" "release_id" "\"<release_id>\"" "name" "\"Implement GET /items endpoint\"" "description" "\"Returns items from SQLite storage\"" "acceptance_criteria" "\"Structural: endpoint file exists. No-stub: inspect the handler for placeholders and exercise its storage path. Behavioral: GET /items returns 200 with JSON array.\""}}
```

Tasks created with a `journey_id` automatically inherit the journey's `epic_id`. You can also pass `epic_id` explicitly if needed.

Use task descriptions or acceptance criteria to declare planning intent.

- Copy the full prerequisite ID into `[[requires: 24]]` or
  `[[requires: 5f1a82be04c9d031]]`. Create the actual dependency with the
  declaring task as the dependent and the referenced task as the prerequisite.
- Use `[[follows-from: 24]]` for provenance.
- Mark the task that must run after the rest of the release with
  `[[plan-role: capstone]]`. Use one capstone per release. It can reach
  prerequisites through a chain of task dependencies.
- Mark a task that integrates the release's plannable component work with
  `[[plan-role: integration]]`. Record a direct dependency between that task
  and each plannable task without the integration role. Choose the direction
  the work requires. For a task that integrates only part of the release,
  describe its actual prerequisites and record those dependencies.

Use lowercase kinds and roles, the exact stored ID, and one declaration per
line or several complete declarations on the same line. ASCII spaces and
tabs can surround the kind, colon and value. Use bare annotations for
declarations and put examples in single-line backtick spans or top-level
backtick or tilde fences. See the `dependency-management` topic for details
about creating edges.

When a task dependency spans two assigned releases, also record a direct
release dependency from the dependent task’s release to the prerequisite’s
release. An unassigned prerequisite still needs the direct task edge.

Weft-local advises on missing task and release links, unresolved typed
prerequisites, multi-task plans without links within the release, and tasks
outside an explicit capstone’s prerequisite chain. For each marked integration
task it advises on missing direct links by task ID, in either direction.
It skips the wiring check when task dependencies are unavailable. It also flags stale
description labels such as a standalone `Backlog` or an old `Release: <id>`.
Update the description after reassigning a task. Retry plan review if
dependency evidence is unavailable.

### Step 6: Track release status

Check how a release is progressing by listing its tasks:

```
{{invoke "tasks" "list" "project_id" "\"<project_id>\"" "release_id" "\"<release_id>\""}}
```

Update release status as work progresses:

```
{{invoke "releases" "update" "id" "\"<release_id>\"" "status" "\"in_progress\""}}
```

### Step 7: Review the release plan (mandatory)

Run a plan review before any implementation begins. Use its findings to
address planning issues before they compound through design and code.

For full plan review with an agentic provider that requires a checkout, use
an absolute path within its configured `review_roots` and keep the checkout
current with its upstream. Omit the `root` argument when weft-local serves the
review. Its structural plan review accepts the release identifier alone.

```
{{invoke "releases" "review" "id" "\"<release_id>\"" "root" "\"<absolute-checkout-path>\""}}
```

Address all findings before creating task assignments or spawning agents.

Review responses identify the producer path with `mode`, `provider`, and
`review_source`. weft-local reports `review_scope: structural`,
`content_evaluated: false`, the checks it ran and their completion. Read those
fields and the limitations with `disposition`. A local `APPROVED` means the
available rules met the plan policy. Feasibility and the substance of the
acceptance criteria still need evaluation. The explicit release transition
evaluates its own gate against current data.

## Release Trains

A train groups releases that form one arc -- for example a platform refactoring arc across v2.0 through v3.0 -- under a shared `train:` label, so you can list the full arc.

`train:` and `phase:` labels **group and number releases; they never order them**. A release in a `phase:3` slot can be claimed, worked on, and deployed while phase 1 is still open. Release ordering is declared only with explicit release dependencies (`releases add_dep`), and those dependencies gate DEPLOYS only: release A cannot deploy while a release it depends on has not reached a success terminal of the release lifecycle (deployed or archived), but a dependency never blocks claiming or starting work on A. Declare ordering with `releases add_dep` (see the `dependency-management` topic), not with labels.

Choosing which train a release belongs to is a decision, not a default. Look for an existing train the release continues, and mildly prefer it: reuse that label when the work is part of the same arc. A genuinely new arc SHOULD get a new train; this is a preference, not a prohibition on creating trains. When it is ambiguous whether the release continues an existing train or begins a new one, ask the operator through the request procedure in “Operator decisions” above before assigning a label.

Check for an existing train with the label-filtered lookup this doc uses elsewhere:

```
{{invoke "releases" "list" "project_id" "\"<project_id>\"" "label" "\"train:<name>\""}}
```

An unfiltered enumeration is not a substitute. It returns `pagination.has_more` and a `count` that is the RETURNED count, not a total, so a truncated listing looks exactly like a complete one; read `has_more` before concluding a train is absent. See "Finding a release by label" and "The pagination contract: has_more" below.

Tag every release in the train at creation time:

```
{{invoke "releases" "create" "project_id" "\"<id>\"" "name" "\"v2.2.0 — Dynamic CLI\"" "labels" "\"train:platform-v2,phase:4\""}}
{{invoke "releases" "create" "project_id" "\"<id>\"" "name" "\"v2.3.0 — Skill Composition\"" "labels" "\"train:platform-v2,phase:5\""}}
{{invoke "releases" "create" "project_id" "\"<id>\"" "name" "\"v2.4.0 — Storage Plugin\"" "labels" "\"train:platform-v2,phase:6\""}}
```

List all releases in a train:

```
{{invoke "releases" "list" "project_id" "\"<project_id>\"" "label" "\"train:platform-v2\""}}
```

### Finding a release by label

Label filtering is how you *locate* a release that already exists, not merely how you
list a train you created yourself. Locating the right release before you file a task into
it — or move a task between releases — is the point: the wrong release is a wrong
destination, and a task filed into it is expensive to extract.

`label` is an **exact-match filter on a single label**: one label per call, no substring
matching, and no way to pass two labels in one call. This is not doc lore — it is declared
by the **active plugin's schema**, which describes the `label` parameter as a single label
for exact-match filtering. The same schema is what `weft releases list --help` renders, so
the schema is the one authority for both the semantics and the limits. To intersect two
namespaces, filter on the more selective of them and narrow the result yourself. `repo:`
is the label that decides deploy-gate targeting, so it is usually the one worth filtering
on:

```
{{invoke "releases" "list" "project_id" "\"<project_id>\"" "label" "\"repo:weft\""}}
```

#### The pagination contract: `has_more`

The effective default limit and maximum limit come from the **active plugin's schema**,
so they differ between deployments and must not be memorised.

On the CLI, `weft releases list --help` renders that schema and is the authority — read
the limits in force there rather than trusting a remembered number. Over MCP there is no
`--help`; the same limits are carried by the `releases` tool schema the client already
holds, so read them from that schema.

Read `has_more` before drawing conclusions from a release list. In
weft-local, the encoded byte budget can end a page before it reaches `limit`.
While `has_more=true`, repeat the same query at the current `offset` plus
the actual page count (`pagination.count` or `pagination.returned`,
depending on the provider). Continue until `has_more=false`. Use a
`label` filter when looking for one train or ticket.

Review all releases in a train with bounded concurrency:

```
{{invoke "releases" "review_train" "train_label" "\"train:platform-v2\"" "concurrency" "3"}}
```

With weft-local, use the same command without `roots`; the rootless form is
complete there, and neither `root` nor `roots` is supported.

The train review summarizes each release's outcome, blocking findings,
advisories, and source mode. weft-local also reports structural check
completion per release. Treat `can_transition` as a readiness hint and use
the release update to request the transition. Review the train before
burndown to see which releases need attention.

Labels use `namespace:value` format. Useful namespaces:

| Namespace | Purpose | Examples |
|-----------|---------|----------|
| `repo:` | Which repository the release ships from — decides deploy-gate targeting and which checkout an agent can reach | `repo:weft`, `repo:my-service` |
| `train:` | Group releases in an arc (groups and numbers only; orders nothing) | `train:platform-v2`, `train:sdlc-gates` |
| `phase:` | Number a release within a train (groups and numbers only; orders nothing) | `phase:1`, `phase:6` |
| `scope:` | What area of the system | `scope:plugin`, `scope:core`, `scope:infra` |
| `priority:` | Urgency | `priority:high`, `priority:low` |
| `risk:` | Risk level | `risk:high`, `risk:low` |

With the bundled `weft-local` plugin, set `repo:<name>` to the **basename of the
Git worktree you will deploy from**. The `release_shipped` gate and release
code review read only a nonblank `repo:` label. A `scope:` label describes a
work area and never names a repository, even when its value equals the
checkout's name. The gate refuses a basename mismatch and names the expected
directory. A release without a usable `repo:` label is refused and asked to add
`repo:<name>`.

When creating a release train, always tag every release in the train at creation time. This makes it possible to see the full arc, check progress across the train, and understand where a single release fits in the larger plan.

## Release Deployment Gates

Before marking any release as `deployed`, verify every gate:

- **All tasks must be terminal.** Run `{{invoke "tasks" "list" "project_id" "\"<project_id>\"" "release_id" "<id>"}}` and follow `has_more`, advancing by the actual number of rows returned on each page. Confirm every task is `completed` or legitimately `cancelled`. Cancellation is a scoped decision with a recorded reason, not a way to hide incomplete work. Follow the release-deploy-ceremony topic for the full gate contract.
- **Verify agent-completed work.** If tasks were completed by agents but the database status was not updated (due to auth expiry, network failure, or agent crash), verify the work independently and update the status before marking the release deployed.
- **Run the release test suite.** Execute the full test suite for all packages affected by the release. All tests must pass.
- **Document task movements.** If a task was moved to another release during development, document the move in the task description with the reason and the target release ID.

## Release Statuses

| Status | Meaning |
|--------|---------|
| planned | Scoped and defined, work not started |
| in_progress | Active development underway |
| deployed | Shipped to production |
| cancelled | Abandoned, will not be delivered |
| archived | Historical record, no longer active |

## Key Principle

Prefer many small releases over few large ones. Each release should be independently deployable and deliver measurable value.
