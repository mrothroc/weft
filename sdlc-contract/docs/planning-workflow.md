# Planning Workflow

Turn a design conversation into structured, executable work. Use this when you have a clear understanding of what to build and need to organize it into releases, tasks, and dependencies.

## When to Use This

You've had a design conversation and reached alignment on the approach. Now you need to:

1. Structure the work into releases with proper sequencing
2. Create tasks with acceptance criteria that agents can verify
3. Record dependency chains to guide work sequencing
4. Record architectural decisions in the knowledge base

## Step-by-Step Process

### Step 1: Read the Process Docs

Before creating anything, read the relevant documentation:

```
{{invoke "docs" "get" "topic" "\"release-planning\""}}
{{invoke "docs" "get" "topic" "\"acceptance-criteria\""}}
{{invoke "docs" "get" "topic" "\"dependency-management\""}}
```

### Step 2: Identify Releases

Group the work into releases. Each release should be independently deployable and deliver measurable value. Prefer many small releases over few large ones.

Before creating a new release, check whether a suitable one already exists by filtering
on its label — do not assume a release is absent because a bare listing did not show it.
A listing answers with `has_more`, and `has_more=true` means the listing is incomplete, so
the release you are looking for may simply be off the page. Narrow by label and look
again:

```
{{invoke "releases" "list" "project_id" "\"<project_id>\"" "label" "\"repo:weft\""}}
```

The "Release Trains" section of the release-planning doc carries the full discovery and
pagination contract.

If the work has a natural sequence (e.g., spec first, then implementation, then cleanup), group it with `train:` and `phase:` labels. Those labels group and number releases and never order them; declare any deploy order with an explicit release dependency (`releases add_dep`), which gates deploys only.

```
{{invoke "releases" "create" "project_id" "\"<pid>\"" "name" "\"v1.0 — First Thing\"" "labels" "\"train:my-train,phase:1\""}}
{{invoke "releases" "create" "project_id" "\"<pid>\"" "name" "\"v1.1 — Second Thing\"" "labels" "\"train:my-train,phase:2\""}}
{{invoke "releases" "add_dep" "release_id" "\"<v1.1 release id>\"" "depends_on_release_id" "\"<v1.0 release id>\""}}
```

Before adding tasks, compare existing scoped work with the current implementation.
Reconcile stale premises and extend a suitable task before creating a duplicate.
An implemented behavior is not by itself authority to close a task whose acceptance
evidence or scope still needs review.

### Step 3: Create Epics and Journeys

Organize work within releases:

```
{{invoke "epics" "create" "project_id" "\"<pid>\"" "name" "\"Feature Area\""}}
{{invoke "journeys" "create" "epic_id" "\"<eid>\"" "name" "\"Specific Workflow\""}}
```

### Step 4: Create Tasks with Acceptance Criteria

Every task MUST address structural, no-stub and behavioral acceptance criteria.
Use the acceptance-criteria topic for their scope and evidence requirements.
Three labels alone do not prove an implementation works.

```
{{invoke "tasks" "create" "project_id" "\"<pid>\"" "journey_id" "\"<jid>\"" "release_id" "\"<rid>\"" "name" "\"Implement X\"" "description" "\"What to do and why\"" "acceptance_criteria" "\"Structural: test -f pkg/x.go. No-stub: inspect the changed implementation for placeholders and exercise its required branches. Behavioral: go test -run TestX ./pkg/x/... -v passes.\""}}
```

**Acceptance criteria rules:**
- **Structural**: files exist, functions declared, packages compile
- **No-stub**: required behavior is implemented; marker searches are narrow cues, not proof
- **Behavioral**: tests pass, commands produce expected output, real verification

For a safeguard task, use the poka-yoke section of the acceptance-criteria topic:
name the mistake, first harmful effect, owning boundary, coverage and no-effect
evidence. Keep prevention, detection and advice distinct. Apply this within the
existing release scope rather than opening a parallel safety-framework release.

If a task requires design before implementation, add `needs_design=true`.

### Step 5: Wire Dependencies

Only create dependencies when technically required — one task cannot start without another's output.

```
{{invoke "tasks" "add_dep" "task_id" "\"<blocked>\"" "depends_on_task_id" "\"<blocker>\""}}
```

Claims in `weft-local` skip dependency checks.
Before dispatching implementation, list the task's blockers and read their
current statuses as described in the `dependency-management` topic.

Do NOT create dependencies for:
- Personal preference or habit
- Thematic grouping ("both touch auth")
- Things that can be done in parallel

### Step 6: Record Decisions

Search `{{invoke "knowledge" "search"}}` first. If no human decision applies,
use the active provider that serves decisions to call
`{{invoke "decisions" "request"}}` with the project ID, options
and a recommendation in the question. Continue unblocked work. Use
`{{invoke "decisions" "await"}}` or `{{invoke "decisions" "list" "view" "requests" "state" "all" "project_id" "\"<project_id>\""}}`
to check the request. When the operator uses `{{invoke "decisions" "answer"}}`,
weft-local records the choice in knowledge automatically. Never write agent conclusions to
the KB. See `{{invoke "docs" "get" "topic" "agent-supervision"}}` § "Only decisions
that outlive the release belong in the knowledge base" for the record test, when
to use a request, and where one-off approvals go instead.

Read the recorded decision back with `{{invoke "knowledge" "get" "decision_id" "\"<answer.knowledge_decision_id>\""}}`
and cite that ID. Search can lag. Never substitute `results[0]` or file a
duplicate after an empty search. A rising result count is not proof the record is yours.
An ambiguous submission must be reconciled before any retry using the request list.

### Step 7: Review the Plan

Run a plan review on each release before starting implementation:

For full plan review with an agentic provider that requires a checkout, use
an absolute path within its configured `review_roots` and keep the checkout
current with its upstream. Omit the `root` argument when weft-local serves the
review. Its structural plan review accepts the release identifier alone.

```
{{invoke "releases" "review" "id" "\"<rid>\"" "root" "\"<absolute-checkout-path>\""}}
```

For a release train, review the full train before dispatch:

```
{{invoke "releases" "review_train" "train_label" "\"train:<name>\"" "concurrency" "3"}}
```

For train review with weft-local, omit `roots`.

Address findings before spawning agents. With weft-local, review the
`checks_run`, `check_results`, and `limitations` for each release.
`APPROVED` reports the local structural policy outcome. The release update
evaluates current transition preconditions separately.

## Checklist

Before handing off to implementation:

- [ ] All releases have clear descriptions and train labels (if sequenced)
- [ ] All tasks have 3-category acceptance criteria (structural + no-stub + behavioral)
- [ ] Dependencies reflect only technical requirements, not preferences
- [ ] Human decisions are recorded in the knowledge base
- [ ] Plan review has been run and findings addressed
- [ ] Release dependencies reflect deployment order

## Common Mistakes

- **Skipping acceptance criteria** — tasks without verifiable AC lead to stub implementations
- **Over-linking dependencies** — most tasks should have 0-1 dependencies
- **Forgetting the knowledge base** — human decisions that aren't recorded get re-asked
- **Massive releases** — if a release has more than 8 tasks, split it
- **Skipping plan review** — the highest-leverage gate in the pipeline
