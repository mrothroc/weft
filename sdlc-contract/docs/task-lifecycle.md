# Task Lifecycle

Every task follows a status progression from creation through completion. Understand the transitions, claim rules, and design enforcement to work effectively.

## Status Flows

### Simple tasks (no design required)

```
todo -> claimed -> in_progress -> completed
```

### Design-required tasks

```
needs_design -> design_ready -> ready_for_implementation -> claimed -> in_progress -> completed
```

Tasks can also move to `cancelled` or `blocked` from most states.

## Creating Tasks with Design Requirements

When creating a task that requires design review before implementation, set `needs_design=true`:

```
{{invoke "tasks" "create" "project_id" "\"<project_id>\"" "name" "\"Build CSV export\"" "needs_design" "true"}}
```

The task is created in `needs_design` status instead of `todo`. It must go through the full design workflow before it can be claimed for implementation (when design enforcement is enabled).

## Claiming a Task

Claim a task to signal you are working on it. Tasks in `todo` or `ready_for_implementation` can be claimed directly:

```
{{invoke "tasks" "claim" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\""}}
```

Claims in `weft-local` skip dependency checks, and ordinary entry into
`in_progress` requires completed blockers.
Use the `dependency-management` topic to check blocker statuses before
dispatching implementation.

Tasks in `needs_design` status **cannot be claimed** when design enforcement is enabled (the default). They must first pass through the design workflow to reach `ready_for_implementation`.

After claiming, log progress within 30 minutes. If no progress is logged, the claim auto-reverts and the task returns to its previous status. This prevents tasks from being stuck in a claimed state.

## Progress Logging

Log progress every 30-60 minutes while working. Include the percentage complete and a brief note about what was accomplished:

```
{{invoke "tasks" "log_progress" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "percentage" "25" "notes" "\"Implemented CSV serializer, working on streaming endpoint\""}}
```

```
{{invoke "tasks" "log_progress" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "percentage" "70" "notes" "\"Endpoint working, writing integration tests\""}}
```

Progress logs serve two purposes: they prevent claim timeout and they create an audit trail of work done.

## Dispatching work

<!-- weft:generated id=dispatch-task-lifecycle -->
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
<!-- /weft:generated id=dispatch-task-lifecycle -->

## Inspecting the worker queue

Use the active plugin's public queue read to audit persisted dispatch rows:

```
{{invoke "tasks" "list_queue" "project_id" "\"<project_id>\""}}
{{invoke "tasks" "list_queue" "all_projects" "true" "state" "\"leased\""}}
```

Use the command's generated `--help` for filters and pagination bounds. Workspace
scope follows ordinary task lists; a task ID only narrows that scope. An intentional
all-project inventory also includes rows whose task or project no longer exists.
The read concerns the explicit worker queue, not the scheduler's computed frontier.

Each item represents one dispatch, so repeated dispatches of a task are separate
rows. Pages use enqueue order with a stable row-ID tie-break; advance by the page's
count while `has_more` is true. Each page is one live snapshot. Pause concurrent
changes if a multi-page audit must describe a single stable inventory.

The bundled plugin maps persisted queue status to the public queue state, preserving
the terminal kind, the stored lease holder and timestamps, and the terminal time. A
terminal row keeps its LAST lease holder and the time of its final lease: lease
history is part of the dispatch record, not evidence of a live lease. Expired leases
remain reported as leased until a writer changes them. Reading never reaps or repairs
a row. Current worker escalation ends a queue lease as failed; the escalation details
live in the escalation record, so queue failure alone does not identify its cause.

**Terminal time records when the dispatch ended.** `terminal_at` is set by the writer
that moves a row to a terminal state — completion, failure, or a sweep of a row whose
task is already outside the work states. It is null for every non-terminal row, and
null for a row that became terminal before the terminal timestamp existed: the schema
change backfills nothing, because task completion time and read time are not the time
of a particular dispatch. The ended lease's expiry is cleared, but `leased_at` and
`lease_holder` are preserved, so a terminal row names the worker that held its last
lease. A lease reclaimed after expiry overwrites `leased_at` and `lease_holder`, so
they describe the final lease only, not every attempt. This read supports
terminal/leased burndown audits, but a terminal row predating the upgrade has no end
time to report.

The queue action of the host's MCP-only `daemon` tool remains a queue-administration surface. When that
capability is absent, its refusal identifies the missing capability and includes
an inspection hint supplied by the active provider, when available. This does not
enable local cancel or requeue operations. A provider without the public read
capability refuses explicitly instead of returning an apparently empty queue.

## Recorded gate evaluations (weft-local)

Read a task's persisted gate evaluations through the local tasks tool:

```sh
weft tasks list_gate_evaluations --task-id <task_id> --limit 50 --offset 0
```

The MCP `tasks` tool uses the same handler and arguments:

```json
{"action":"list_gate_evaluations","task_id":"<task_id>","limit":50,"offset":0}
```

Successful responses contain `action`, `success`, `task_id`, `status`,
`gate_evaluations`, `count`, `total_count`, and `pagination`:

| Status | Meaning |
|---|---|
| `ok` | The task has recorded evaluations. An offset beyond the history returns an empty page with this status. |
| `empty` | The configured audit store contains no gate evaluations for this task. The array is `[]` and `total_count` is zero. |
| `recording_unavailable` | The audit progress port is not configured (`reason: audit_progress_not_configured`). The array is `[]`, but `total_count` and `pagination` are null because history is unknown. |

A gate record with `outcome: unavailable` is still an available audit record;
it does not mean recording is unconfigured. Missing tasks, storage failures and
recognizable malformed or unsupported audit records return errors, not empty histories.
An empty history does not prove that older workers evaluated no gates: historical
instrumentation may have been absent or incomplete.

Each array entry preserves the canonical
`GateEvaluationRecord` in `core/executor/gate_evaluation.go`
fields and outcome vocabulary. It adds `progress_id` and `logged_at`, the durable
receipt timestamp in UTC, not an evaluation-start time. Legacy missing fields
remain empty; current task settings are not substituted. Worker and scheduler
records share this stored format and are both included.

An error outcome identifies an attempted evaluation that could not produce a
verdict. Its error class and diagnostic explain the failure; it is not a rejection
or a passing verdict. Ineligible errors still fail once without escalation and
retain their existing failure reason. WorkflowRunner requires acknowledged audit
recording for every outcome; a missing recorder or failed write stops progression
and preserves task lifecycle and recovery material. RunnerRuntime's unavailable
and error outcomes are recorded; its ordinary verdicts currently only feed metrics.

Records are oldest first, with insertion order breaking timestamp ties. Pagination
applies after excluding ordinary progress notes; `count` is the page length,
`total_count` counts all matching records, and `pagination` contains `limit`,
`offset`, `returned`, and `has_more`. The default limit is 50, capped at 200.
Advance offset by `returned` while `has_more` is true. Pages are separate reads;
a concurrently growing history is not a fixed snapshot. Reading currently scans
all progress for the task, even for a small page.

This is the full-record read contract. For a remote execution summary, run
`weft tasks watch <task-id> --snapshot`. Use
`{{invoke "tasks" "get" "task_id" "\"<task-id>\""}}` for lifecycle status.

## Design Enforcement

When a task has status `needs_design`, it must go through the full design workflow before implementation. This is not a formality — each stage in the pipeline verifies properties that no later stage can check. Skipping the design stage means:

- **Reference constraints are not materialized.** Tasks that port, adapt, or build on existing code must enumerate what they're building against. Without a design, agents implement from the task description alone, which compresses away critical constraints (impedance mappings, protocol details, retry logic).
- **KB decisions go unaddressed.** The design is where the author shows that prior decisions relevant to the task's domain are addressed, and where a reviewer can check that. Code review cannot retroactively detect missing constraints it doesn't know about. Weft-local's structural review looks for references to matching human decisions in the task's project. The independent reviewer judges whether the design follows applicable decisions.
- **Errors become undetectable.** A well-written reimplementation that misses critical behavior will pass code review. Only the design stage can catch "correct code, wrong design."

The workflow:

1. **Create or revise the design**: `{{invoke "designs" "create" "task_id" "\"<task_id>\"" "problem_analysis" "\"...\"" "proposed_solution" "\"...\""}}` (one parameter per design section; see the design-documents topic)
2. **Submit for review**: `{{invoke "designs" "review" "task_id" "\"<task_id>\""}}`
3. **Read the review response before acting.** If it approves and reports a `status_transition` to `ready_for_implementation`, begin work. If `status_transition` is `null`, the review was a structural precondition and approved nothing (weft-local's review always is). An independent reviewer, neither the design's author nor the task's current claimant, then records the verdict with `{{invoke "designs" "attest" "task_id" "\"<task_id>\"" "structural_review_id" "\"<structural_review_id>\"" "reviewer_id" "\"<independent_reviewer_id>\"" "reviewer_kind" "\"<agent|human>\"" "verdict" "\"<APPROVED|NEEDS_REVISION>\""}}`. An approving attestation moves the task to `ready_for_implementation`. See `{{invoke "docs" "get" "topic" "\"design-documents\""}}` for who may attest.
4. **If the verdict is NEEDS_REVISION**: read the findings, revise, and review again. A verdict recorded for an earlier revision does not carry over to the revised design.

In the default workflow, implementation requires design approval and admission
through `ready_for_implementation`. The task is claimable as design work, so the
implementer claims it first and writes the design under that claim.

On weft-local, `force=true` on task `update` or `batch` can skip normal status
transition checks and bypass reaching the design workflow. An explicit design
review still runs its checks. Other providers define force per action. Follow
the ordinary design workflow for tasks that reference existing code.

### Claiming a needs_design task

When you claim a task that is in `needs_design`, the response includes design guidance. If a design already exists, retrieve it with its review feedback first:

```
{{invoke "designs" "get_by_task" "task_id" "\"<task_id>\""}}
```

Read the review findings, revise the design to address them, then re-store and re-submit for review.

## Moving to In Progress

After claiming, transition to in_progress when you begin active implementation:

```
{{invoke "tasks" "update" "id" "\"<task_id>\"" "status" "\"in_progress\""}}
```

## Completing a Task

Before marking a task complete, verify all acceptance criteria pass (see `{{invoke "docs" "get" "topic" "\"acceptance-criteria\""}}`). Then run a code review for implementation tasks:

```
{{invoke "code" "review" "code_files" "\"pkg/export/csv.go,pkg/export/csv_test.go\"" "guidance" "\"Implemented CSV export with streaming endpoint\""}}
```

When weft-local serves the review, read the structural checks, their
completion and limitations alongside the outcome. Report the static check
result separately from the build, test and acceptance evidence.

Mark the task complete with a summary of what was done:

```
{{invoke "tasks" "complete" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "summary" "\"Implemented CSV export with streaming endpoint. All tests pass. Code review clean.\""}}
```

## Inspecting and resolving escalations

In the unified model, an engine escalation is a decision request whose
subject is the parked run (`subject_kind=run`). The engine supplies the
choices. Do not file a second project request. A parked run is a pending
decision request with its options:

```
{{invoke "decisions" "list" "view" "\"requests\"" "state" "\"pending\"" "project_id" "\"<project_id>\"" "task_id" "\"<task_id>\""}}
```

Answer it with `{{invoke "decisions" "answer"}}`, using the request ID and the
key of an option whose effect is `redirected`:

```
{{invoke "decisions" "answer" "request_id" "\"<request_id>\"" "option" "\"<option_key>\"" "note" "\"<answer>\"" "decided_by" "human"}}
```

That resumes the task from where it parked: the retained lease head, at the
interrupted stage, with the answer in the engine's context. No manual redispatch
is needed. A run parked ad hoc resumes on its ad hoc placement, or on a pool
worker with `--placement pool`. A run that did not negotiate continuation
reports `unavailable` and keeps the existing hand-off: its answer is recorded
and the task and queue are left unchanged, and the deprecated aliases `tasks
list_escalations`, `worker escalations` and `tasks resolve_escalation` still
reach the existing local inbox. If the parked branch is gone, the answer is
refused with a typed recovery error and no fresh run starts.

List pending worker escalations for the current project:

```
{{invoke "worker" "escalations"}}
```

The bundled task tool also exposes a convenience view over the same local
inbox, optionally filtered by task.

```
{{invoke "tasks" "list_escalations" "task_id" "\"<task_id>\""}}
```

In the local backend, use a session rooted in the project where the worker wrote
the escalation. A cross-directory lease may write in a different root from the
worker's boot root. Sharing `--db` does not combine escalation stores. A session
started before the first escalation can see later writes without restarting;
listing an absent store returns an empty list and creates no daemon files.

To record a human answer without restarting work:

```
{{invoke "tasks" "resolve_escalation" "escalation_id" "\"<escalation_id>\"" "answer" "\"Reviewed; keep the task paused for manual follow-up\""}}
```

Local resolution records the answer, time and operator; it leaves the task and
queue unchanged. A missing record returns `NOT_FOUND`. If the intent is to resume
work, call the MCP `daemon` tool with `action=redispatch` while the escalation is still pending.
redispatch handles its own resolution. Do not resolve first and then redispatch.

## Releasing a Claim

If you cannot finish a task, release your claim so someone else can pick it up:

```
{{invoke "tasks" "release" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "reason" "\"Blocked on external API access\""}}
```

## Status Reference

| Status | Meaning |
|--------|---------|
| todo | Created, not yet started |
| claimed | Someone has taken ownership |
| in_progress | Active work underway |
| completed | Done, all criteria verified |
| cancelled | Abandoned |
| blocked | Waiting on an external dependency |
| needs_design | Requires a design document before implementation |
| design_ready | Design stored, pending review |
| ready_for_implementation | Design approved, ready to be claimed and built |

## Deferring Work

It is fine to defer work that is out of scope for the current task. But deferred work **must** be captured as a task — otherwise it is lost.

When you defer work:

1. **Create a task immediately** — don't wait until the end of the session. Use `{{invoke "tasks" "create"}}` with a clear description of what was deferred and why.
2. **Add dependency links** — if future tasks depend on the deferred work, add the dependency: `{{invoke "tasks" "add_dep" "task_id" "\"<blocked>\"" "depends_on_task_id" "\"<deferred>\""}}`.
   Check the linked blockers before dispatching implementation as described
   in the `dependency-management` topic.
3. **Assign to the right release** — if the deferred work is a prerequisite for an upcoming release, add it to that release.

Common patterns that signal deferred work:
- "deferred to avoid scope creep"
- "left for later / not yet wired"
- "out of scope but needed for X"
- "implementation exists but isn't integrated"
- Created an interface but didn't wire the injection point

**Rule: If you say "later" about any work item, create the task now.** The completion checklist (step 8) enforces this, but catching it at the point of deferral is better than catching it at completion.

## Common Mistakes

- Claiming a task and not logging progress within 30 minutes (claim auto-reverts)
- Skipping `{{invoke "code" "review"}}` before completion
- Trying to complete a `needs_design` task without going through design review
- Not reading review feedback before revising a design
- Deferring work without creating a follow-up task (the most common cause of gaps between releases)
