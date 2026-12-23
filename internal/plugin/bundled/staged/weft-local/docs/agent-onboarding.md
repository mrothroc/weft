# Agent Onboarding

Join existing work: orient yourself, understand the project, and start working productively.

The numbered steps assume a project and task already exist. For a new repository or
first-time setup, discover the active provider’s first-use documentation with
`{{invoke "docs" "list"}}`. The `weft-local` plugin supplies `first-use`
and `first-use-recipes`.

If your assignment is a taskless foreground prompt from
`weft tasks dispatch --placement adhoc`, work in the provisioned checkout and
report the result and the checks you ran to the caller. That prompt creates no
task to claim or complete. For a manual task handoff, claim your own task as
described below. The caller saves the run ID and retained branch, reviews the
base-to-head diff and reruns the checks independently. See
`{{invoke "docs" "get" "topic" "agent-supervision"}}` for choosing a placement and
reading its result.

The steps below form a verification pipeline. Follow the active workflow's gates
and read their actual scope: a structural check does not establish semantic
correctness. When the task addresses a foreseeable mistake, use the poka-yoke
standard in `{{invoke "docs" "get" "topic" "\"acceptance-criteria\""}}` to distinguish
prevention at the effect boundary from detection and agent advice.

## Read scope prerequisite

Use the task's `project_id` in list/search examples below. Alternatively, bind the
checkout with `weft workspace bind <workspace-name>` after assigning its projects
with `weft workspace assign <workspace-name> <project-id>`. Workspace reads union
those projects; a workspace with no projects or an unbound directory refuses with
`WORKSPACE_SCOPE_REQUIRED`. An explicit project wins. Only deliberate cross-project
inventory uses `all_projects=true` (CLI `--all-projects`). A release ID or label is
an additional filter, not project scope. Inspect `applied_filters.scope` and
`applied_filters.source` on every successful list/search response.

MCP calls have no caller cwd: one daemon uses the workspace of its
`WEFT_PROJECT_ROOT`. Rebinds take effect on the next CLI invocation or daemon
restart. Worktrees share the repository binding, but local stores remain separate;
use the same explicit `--db` for shared assignments. A different store without
assignments refuses instead of returning an empty list.

## Step 1: Discover Project State

Get an overview of the project and its current work:

```
{{invoke "projects" "list"}}
```

Pick the relevant project and examine it:

```
{{invoke "projects" "get" "id" "\"<project_id>\""}}
```

List open tasks to see the work queue:

```
{{invoke "tasks" "list" "project_id" "\"<project_id>\"" "status" "\"todo\""}}
```

List in-progress work to understand what is actively being done:

```
{{invoke "tasks" "list" "project_id" "\"<project_id>\"" "status" "\"in_progress\""}}
```

## Step 2: Understand Your Task

Read the full task description, acceptance criteria, and any linked context:

```
{{invoke "tasks" "get" "id" "\"<task_id>\""}}
```

Check if the task has dependencies that must complete first:

```
{{invoke "tasks" "list_deps" "task_id" "\"<task_id>\"" "direction" "\"blocked_by\""}}
```

Claims in `weft-local` skip dependency checks.
Read each blocker's status and choose work whose blockers are `completed`
before starting implementation.

## Step 3: Orient Yourself to the Codebase

At this point you are oriented to the work queue and unoriented to the system you are about to change. This step is a precondition for the ones after it, not background reading: separation of concerns, DRY, and bounded contexts cannot be respected by an agent that has never learned where the concerns and the boundaries are.

Before your first edit, read, in this order:

1. **Your repo's architecture or layering document.** It is the source of truth for what may import what. A green build cannot see a dependency inversion — "no import cycle" is not the test for layering direction.
2. **The nearest package-level context document for the surface you are touching** — the file that states that package's bounded context and links to its detailed docs. If one exists for your area and you have not read it, you are not oriented.
3. **The repo's decision records.** These are decided boundaries, not suggestions. **A decision record that covers your question ANSWERS it, and contradicting one requires operator sign-off and a new record** — it is not a judgement call to make inside your PR.

Find those three artifacts in the repo you are actually in. As illustration only, in one repo they are an architecture document under `docs/`, a per-directory `AGENTS.md`, and an `adr/` directory — do not assume those paths exist here.

### Validate the fence and premise record before your first mutation

Before you edit anything, validate what you were handed. The fence and the
premise record (see `{{invoke "docs" "get" "topic" "agent-supervision"}}` §
"Pre-dispatch premise check") are claims about this checkout, and they were
written by a coordinator working from a possibly older revision. Re-locate the
named symbols in the checkout you actually have, re-run the consumer search that
derived the fence, and check the recorded state — including the **recorded
revision** the coordinator checked against. Each load-bearing claim is
labelled **observed**, **inferred** or **unverified**: re-check every inferred
or unverified claim yourself before you build on it, and treat an observed
claim as true only at the recorded revision.

**If your brief has no fence or premise record, say so to the coordinator and
ask for one.** Do not stall waiting, and do not guess a fence from the task text
— a guessed fence is the task author's assumption wearing a fence's name, and it
is the collision this validation exists to catch. Send the coordinator what you
need (which symbols, at which revision). While you wait, keep doing
read-only work such as orientation and reading the code; make no edits until
the fence is settled.

### Look for an existing solution before you design one

Human decision `db71e471-5ac8-4e82-b1f6-05bb207569e6`: *"always use existing patterns, don't keep reinventing them. This is a single codebase."*

**Before designing a remedy, search for one.** The codebase has usually solved your problem once already on some other surface, and the fix simply did not travel. Search for the mechanism, not only for the symptom. In one measured wave, three separate remedies were reinvented in a single day, each with a shipped implementation already sitting in the tree.

**When you do fix something, name the sibling surfaces carrying the same defect** in your PR body, including the ones you are not fixing. A fix that lands on one of three surfaces without saying so leaves two live defects that now read as absent.

### Say where a new thing belongs

When you ADD something — a type, a package, a script, a document — **state in your PR body which bounded context it belongs to and why.** If you cannot name the context, that is the finding: stop and ask rather than placing it by convenience. Placement that compiles is not placement that belongs.

## Step 4: Design (for `needs_design` tasks)

If the task has status `needs_design`, you write the design, iterate on review, and then carry that context into implementation. The design is your context primer — writing it forces you to understand the problem space, enumerate constraints, and plan the approach. You then implement against this reviewed context.

**Delegating implementation delegates this step too.** If a spawned subagent or external executor (`codex` via `clink`, `gemini`, or another separate context window) will write the code, that same implementer must claim the task, write the design, carry it through review, and then implement it. Calling the executor a tool does not preserve the primer context.

If the original author is genuinely unavailable because they crashed, timed out, or were reassigned, an audited handoff is the sanctioned exception. Follow `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for the claim-time procedure.

**Check for existing designs or review feedback:**

```
{{invoke "designs" "get_by_task" "task_id" "\"<task_id>\""}}
```

If a previous design exists with review feedback, read the findings and revise. If no design exists, create one.

**Write the design.** Include all required sections (see `{{invoke "docs" "get" "topic" "\"design-documents\""}}`). For tasks that port, adapt, or build on existing code, the `problem_analysis` must enumerate:
- Source artifacts — specific files or packages being ported from
- Critical behaviors to preserve — impedance mappings, protocol details, retry logic
- Relevant KB decisions — search first: `{{invoke "knowledge" "search" "project_id" "\"<project_id>\"" "query" "\"<domain terms>\""}}`

**Submit for review:**

```
{{invoke "designs" "review" "task_id" "\"<task_id>\""}}
```

**Iterate until independently approved.** Read every finding, revise and
re-submit through the active review provider. Give the content reviewer the
requirements, source artifacts and relevant decisions. A structural pass alone
does not establish their coverage.

**Verify approval and lifecycle state separately.** Read the task and design
back to confirm the current design has independent approval and the task is
ready for implementation. If weft-local is the active review provider, use
`{{invoke "docs" "get" "topic" "weft-local:design-attestation"}}`. Carry the
reviewed constraints and any explicit limitations into Step 5.

If the task is `todo` (no design required), skip to Step 5.

## Step 5: Claim and Implement

Claim the task and log initial progress immediately. The claim expires in 30 minutes if no progress is logged.

```
{{invoke "tasks" "claim" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\""}}
```

For solo work, move the task to `in_progress` before implementing, as shown in
the solo example in Step 7.

```
{{invoke "tasks" "log_progress" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "percentage" "5" "notes" "\"Claimed task, implementing against approved design\""}}
```

If you completed Step 4, implement against the approved design. The design is your specification — it contains the constraints, reference artifacts, and approach that were verified during review. Do not deviate without updating the design first.

**Do not hand implementation to a new context here.** A spawned subagent or external executor may write the code only if it also owned the task claim, authored the design, and carried that design through review; otherwise keep implementation in the context that completed Step 4.

If that original context is genuinely unavailable because it crashed, timed out, or was reassigned, an audited handoff is the sanctioned exception. Follow `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for the claim-time procedure.

Follow the task lifecycle for your task type:

```
{{invoke "docs" "get" "topic" "\"task-lifecycle\""}}
```

## Step 6: Log Progress Frequently

Log progress every 30-60 minutes with a percentage and brief note:

```
{{invoke "tasks" "log_progress" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "percentage" "50" "notes" "\"Core implementation done, writing tests\""}}
```

This prevents claim timeout and creates a record of work accomplished.

## When You're Blocked

If you cannot complete the task with available tools and information:

1. **Self-assess first.** Can you achieve the same outcome with a different approach, a different tool, or by breaking the problem into smaller steps? Try alternatives before escalating.
2. **Search for prior human decisions.** Check `{{invoke "knowledge" "search" "project_id" "\"<project_id>\"" "query" "\"<your ambiguity>\""}}` for decisions that already resolve the issue. Search treats whitespace-separated terms as case-insensitive literal substrings, matches any term, and ranks by term coverage, title hits, then recency. Before concluding that zero results means no prior decision exists, run a known positive-control query. A zero can also mean the query is too specific or a recent decision has not reached an eventually-consistent search projection. The KB contains human/oracle decisions from previous escalations -- requirements, constraints, and trade-off preferences that only the human can determine.
3. **Be specific.** Log progress describing exactly what is underdetermined -- what you tried, why it failed, and what information or capability would unblock you.
4. **Escalate with structure.** Message the coordinator with: the task ID, what you attempted, why it failed, and what decision or input you need.

Do not spin on an ambiguous problem. If the specification does not resolve the ambiguity, no amount of reasoning within your own context will recover the missing information. Escalate so the coordinator can resolve it or route it to the human.

## Recording Your Decisions

As you work, you will make technical decisions (library choices, API design, error handling strategy). Record these in `.md` files in the repository, co-located with the code they describe:

- **Design rationale**: in the design document via `{{invoke "designs" "create"}}`
- **Implementation decisions**: in an `AGENTS.md` file alongside the affected code
- **Architecture notes**: in `docs/` as markdown files

Do **not** write your own decisions to the knowledge base. The KB is reserved for human/oracle decisions -- answers from the human that resolve specification ambiguities. Your decisions belong in the repo where they are version-controlled and code-reviewable. See `{{invoke "docs" "get" "topic" "agent-supervision"}}` § "Only decisions that outlive the release belong in the knowledge base" for the test a human decision must pass and where one-off approvals go instead.

### Modular documentation convention

Keep documentation modular and layered:

1. **`AGENTS.md` files are concise indexes.** Place them at each relevant directory level. They should summarize the package's purpose, list key files, and link to detailed docs. Keep them under ~200 lines -- agents load them into context automatically (the root one always, a directory's one when they work there), so brevity matters. Codex, pi and Claude Code all read `AGENTS.md`.
2. **Detailed docs live in separate `.md` files.** Architecture decisions, design rationale, and implementation notes go in standalone files (`docs/` or alongside the code). These are read on demand, not always loaded.
3. **Co-locate docs with code.** An `AGENTS.md` in `internal/mcp/` describes MCP tools. An `AGENTS.md` in `plugins/weft-local/internal/gates/` describes the plugin gate pipeline. Agents navigating the codebase find relevant context at each level without reading the entire project.

This structure means agents get fast orientation from `AGENTS.md` files and can drill into detailed docs only when needed.

If the repository already keeps its agent instructions in `CLAUDE.md` files, follow that convention instead, and never mix the two: while any `CLAUDE.md` sits on the path, Claude Code ignores every `AGENTS.md` in the project.

**Important:** `AGENTS.md` files are project configuration owned by the human. Always get human approval before creating or modifying an `AGENTS.md` file, especially at the repo root. You may freely create or update other `.md` files (design docs, decision logs, architecture notes) without asking.

## Step 7: Complete with Evidence

Run every acceptance command and the relevant project checks. Then follow the
completion owner for this assignment:

- **Solo task:** inspect your result, run any review required by the project, and
  complete with the actual evidence below.
- **Native subagent handoff:** report changed files, acceptance results, and any
  remaining concerns to the coordinator. The coordinator verifies and completes
  the task. For release work, the coordinator also owns the release-scoped review;
  follow `{{invoke "docs" "get" "topic" "agent-supervision"}}`.
- **Managed worker workflow:** return the stage result to the worker. It runs the
  configured gates and reports terminal status. Do not call complete to skip ahead.

In this solo example, enter `in_progress` after claiming and before implementing:

```
{{invoke "tasks" "update" "id" "\"<task_id>\"" "status" "\"in_progress\""}}
```

After the work and checks are done, complete the task with your verified result:

```
{{invoke "tasks" "complete" "task_id" "\"<task_id>\"" "agent_id" "\"<your_agent_id>\"" "summary" "\"Added PURPOSE.md; test -s PURPOSE.md passed.\""}}
```

## Available Tools

All tools below are routed identically over MCP (`mcp__weft__<tool>`) and
over the CLI (`weft <tool> <action>`). The SDLC tools
(projects/releases/epics/journeys/tasks/designs/code/knowledge) are provided
by the active SDLC plugin — `weft-local` in local/basic mode, or another
installed storage/review plugin when one is present. The weft host itself is a domain-neutral workflow runner; it
ships the routing surface (`internal/cli/pluginproxy/` and the MCP plugin tool
catalog) but no SDLC semantics. Generic host tools (docs, auth, sync, daemon,
config) ship with the host.

| Tool | Purpose | Owner |
|------|---------|-------|
| projects | Create and manage projects | SDLC plugin |
| releases | Create releases, track status, review release plans | SDLC plugin |
| epics | Group related work into epics | SDLC plugin |
| journeys | Define user journeys | SDLC plugin |
| tasks | Create, claim, track, and complete tasks | SDLC plugin |
| designs | Store and review technical design documents | SDLC plugin |
| code | Run code review on implementation files | SDLC plugin |
| quest | Track cognitive focus with a quest stack | SDLC plugin |
| knowledge | Search human/oracle decisions and other generic knowledge records (core surface; SDLC plugin attaches its own metadata/tagging) | Core surface, SDLC-aware adapters in the plugin |
| docs | Retrieve process documentation (this guide and others; topics ship from the active plugin) | Host + plugin-shipped topics |
| auth | Log in, log out, check authentication status, mode flips | Host |

## Failure Mode: Stale MCP Daemon After Rebuild

The `weft mcp` daemon is a persistent process. `make install` rewrites the
binary on disk, but the running daemon keeps the pre-rebuild code in memory.
`/mcp reconnect` only re-handshakes your MCP client with the same stale
daemon — it does NOT respawn the daemon process.

Since v7.7 the MCP server hard-fails every tool call when the on-disk binary
modtime is newer than the daemon's process start time. The response looks
like:

```
{
  "error": "daemon_stale",
  "message": "weft daemon is stale: binary on disk (modified <T2>) is newer than running process (started <T1>). Fully exit and relaunch your MCP client to pick up the new build.",
  "binary_modtime": "<T2>",
  "daemon_started": "<T1>",
  "recovery_action": "fully exit and relaunch your MCP client (do not just /mcp reconnect — the daemon process must die and respawn)"
}
```

**Recovery:** fully exit and relaunch your MCP client. `/mcp reconnect` is
insufficient — the daemon process must die and respawn so the new binary is
mapped into memory.

**Opt-out (dev only):** set `WEFT_MCP_DISABLE_STALENESS_CHECK=1` for sessions
where the running process and the on-disk binary intentionally diverge (e.g.
`go run`, IDE debug). The guard is disabled silently and tool calls serve
normally.

If you are dispatched to verify an integration and see the `daemon_stale`
error, STOP — your environment cannot observe the new code. Ask the operator
to relaunch their MCP client before resuming verification.

## When to Use Docs

Call `{{invoke "docs" "list"}}` to see all available topics. Retrieve a specific guide when you need it:

- `{{invoke "docs" "get" "topic" "\"release-planning\""}}` -- how to structure and sequence releases
- `{{invoke "docs" "get" "topic" "\"design-documents\""}}` -- design document format and review workflow
- `{{invoke "docs" "get" "topic" "\"acceptance-criteria\""}}` -- writing verifiable acceptance criteria
- `{{invoke "docs" "get" "topic" "\"dependency-management\""}}` -- when and how to link tasks
- `{{invoke "docs" "get" "topic" "\"task-lifecycle\""}}` -- status transitions, claiming, completion
- `{{invoke "docs" "get" "topic" "\"agent-supervision\""}}` -- how to spawn and monitor agents working on tasks
