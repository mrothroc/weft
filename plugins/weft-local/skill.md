# weft-local: SDLC Tools

weft-local provides project management, task tracking, release management, design review, and knowledge management tools for software development lifecycle (SDLC) workflows. All data is stored locally in SQLite.

## Tool Reference

| Tool | Purpose |
|------|---------|
| `projects` | Create, list, get, update, and archive projects. Use `projects action=overview` for a full project summary. |
| `tasks` | Task lifecycle: create, claim, log progress, complete. Manage dependencies with `add_dep`, `remove_dep`, `list_deps`. |
| `releases` | Release management with dependency tracking. Create releases, assign tasks, review release plans. |
| `epics` | Group related tasks into epics for organization and progress tracking. |
| `journeys` | Track user journeys that span multiple tasks or epics. |
| `designs` | Store design documents for tasks and run the structural review, then record an independent reviewer's verdict with `designs attest`. |
| `decisions` | Record human decisions (requirements, priorities, trade-offs) in the knowledge base. |
| `knowledge` | Query the knowledge graph for context and prior decisions. |

## Standard Workflow

The SDLC workflow follows six stages. Use the tools at each stage as described below.

### 1. Plan

Create a project and define releases with dependencies to establish scope and sequencing.

```
projects action=create name="My Project"
releases action=create project_id="<id>" name="v1.0" description="Initial release"
releases action=create project_id="<id>" name="v1.1" description="Follow-up"
releases action=add_dep release_id="<v1.1_id>" depends_on_release_id="<v1.0_id>"
```

Break releases into tasks. Use `epics` to group related tasks within a release.

```
epics action=create project_id="<id>" name="Auth System"
tasks action=create project_id="<id>" release_id="<id>" name="Implement login" needs_design=true
```

### 2. Design

For tasks created with `needs_design=true`, store a design document before implementation can begin. A review-ready design has six sections, in this order: `problem_analysis`, `proposed_solution`, `implementation_plan`, `technical_decisions`, `testing_strategy`, and `risk_assessment`.

```
designs action=create task_id="<id>" problem_analysis="..." proposed_solution="..." implementation_plan="..." technical_decisions="..." testing_strategy="..." risk_assessment="..."
```

weft-local accepts an incomplete draft here — at least one non-empty section — and the design review gate enforces completeness of all six ("missing required section"). A remote storage provider may require every section at store time, so always send all six.

### 3. Review

On weft-local, `designs review` checks structure and looks for references to
matching human decisions in the task's project. It returns a revision-bound
`structural_review_id` with `status_transition: null`. Resolve findings or an
unavailable check and rerun review before attesting. New approval requires the
latest passing receipt with a completed decision check.

You supply the judged review. Spawn an independent reviewer agent — not the design's author and not the task's current claimant — or ask the human, and record that reviewer's verdict with `designs attest`, naming the `structural_review_id` the review returned:

```
designs action=attest task_id="<id>" structural_review_id="<review_id>" reviewer_id="<independent_reviewer_id>" reviewer_kind="<agent|human>" verdict="<APPROVED|NEEDS_REVISION>" findings=[{"message": "..."}]
```

The same call from the CLI:

```
weft designs attest --task-id <id> --structural-review-id <review_id> --reviewer-id <independent_reviewer_id> --reviewer-kind <agent|human> --verdict <APPROVED|NEEDS_REVISION>
```

- **APPROVED** — the design is approved and the task moves to `ready_for_implementation`. Findings default to an empty list when you supply none. Approval is immutable for that revision: to change it, revise the design, re-run the structural check and attest the new revision.
- **NEEDS_REVISION** — the task returns to `needs_design` and nonempty findings are required; retrieve the design with `designs action=get` before revising.

The review happens in the design phase, before implementation starts and while no completion lock is held.

**You are the reviewer of record.** Never submit a verdict that was not obtained. If you attest under your own identity, you must yourself be independent of the design's author and the task's current claimant; attesting under another alias, or switching `reviewer_kind`, does not create independence. This local mechanism cannot authenticate reviewer aliases — it records the identity you declare, not proof that an independent reviewer performed the review. If independent review is unavailable, only a local operator may use the audited override documented in `weft docs get --topic design-attestation`. Approval never waives dependency checks, authorship continuity, or release prerequisites.

With another review provider installed, follow that provider's review instead.

### 4. Implement

Claim the task, log progress regularly, and do the work.

```
tasks action=claim task_id="<id>" agent_id="my-agent"
tasks action=log_progress task_id="<id>" agent_id="my-agent" percentage=30 notes="Schema migration done"
tasks action=log_progress task_id="<id>" agent_id="my-agent" percentage=80 notes="Tests passing"
```

**Critical:** Log progress within 30 minutes of claiming. The claim timeout is 30 minutes — if no progress is logged, the task reverts to its previous status and becomes available for other agents.

### 5. Verify

Run code review before marking a task as complete. weft-local runs deterministic static checks on the files you name; it does not compile, run tests or call a model.

```
code action=review code_files="<changed files>" guidance="<what changed>"
```

Trust the code review result over self-assessment. Address CRITICAL and HIGH findings before proceeding.

Before deploying a release, run one release-scoped review of its complete related file set, from a clean checkout at the commit being deployed. That review records the evidence the deploy gate reads; an unscoped review does not:

```
code action=review project_id="<id>" release_id="<id>" root="<absolute checkout>" code_files="<release files>" guidance="<what shipped>"
```

### 6. Integrate

Complete the task and check the project overview.

```
tasks action=complete task_id="<id>" agent_id="my-agent"
projects action=overview project_id="<id>"
```

## Task Lifecycle

Tasks follow a defined state machine. The standard flow is:

- **Simple tasks:** `todo` → `claimed` → `in_progress` → `completed`
- **Design-required tasks:** `needs_design` → `design_ready` → `ready_for_implementation` → `claimed` → `in_progress` → `completed`

In `weft-local`, use `tasks action=add_dep` to record prerequisites for planning
and scheduling. Claims skip dependency checks, and ordinary implementation
entry requires completed blockers. Before dispatching implementation, use
`tasks action=list_deps task_id=<task_id> direction=blocked_by` and read each blocker's status.

## Key Patterns

**Breaking down work:** Create a project, then releases for each milestone. Add dependency edges between releases so they deploy in order. Within each release, create tasks and group related ones under epics.

**Using the knowledge base:** Record human decisions — scope boundaries, architectural choices, priority calls — with `decisions action=create`. These are the decisions only a human can make. Agent decisions (implementation trade-offs, library choices) belong in design documents or repo markdown, not the knowledge base.

**Tracking journeys:** Use `journeys` to model user-facing workflows that span multiple tasks. Journeys connect to epics and provide a user-centric view of progress.

## Anti-Patterns

- **Skipping design review.** For complex tasks, the design gate catches structural problems before implementation begins. Do not bypass it.
- **Forgetting to log progress.** The 30-minute claim timeout exists to prevent task hoarding. Log progress early and often with `tasks action=log_progress`.
- **Bypassing gates.** Design review, plan review, and code review gates exist for quality. Work with the gate feedback, not around it.
- **Storing agent decisions in the knowledge base.** The `decisions` tool is for human decisions only. Agent decisions belong in design documents (`designs`) or repository documentation.
- **Creating tasks without a project.** Every task belongs to a project. Create the project first.
