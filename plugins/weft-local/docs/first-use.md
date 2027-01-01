# First useful result

<!-- weft:source-only -->
> Reading the repository source? Build and install weft first (README § From
> source), then run `weft docs get --topic first-use` for copyable CLI commands,
> or request that topic through MCP for tool calls. The source below contains
> invocation templates. This guide is owned and served by the bundled
> `weft-local` plugin.
<!-- /weft:source-only -->

Use this guide when starting with Weft in a repository. Finish with one small
change, a recorded task, and verification evidence you can inspect. Weft OSS
works with its bundled local plugin; no hosted service or Weft account is needed.
Your coding agent needs its own model access.

## Where Weft Fits

Weft sits below a team tracker. Tickets in GitHub Issues, Linear, or Jira carry
the feature, its benefit, and team triage; one ticket becomes one weft release
(or epic), and that release is the implementation plan. Its tasks, ordering,
acceptance criteria, gates, and evidence stay with the people and agents doing
the work. Size the ticket first: one release, a release train, or a one-off job.
Plan size and execution are separate choices: a one-off job or a release task
can run through foreground ad hoc dispatch (`weft tasks dispatch --placement
adhoc`), a pool worker, or you/another agent. Judge ad hoc's value by what the
user has installed and logged in; apply `{{invoke "docs" "get" "topic"
"release-planning"}}` § "Choose An Engine For Ad Hoc Dispatch" and run the
§ "Before Your First Ad Hoc Run" checklist before the first run. Weft does not
import tickets as tasks or export tasks as tickets, and there is no tracker
sync. Link the work back to its ticket with a `ticket:<system>:<id>` release
label — for example `ticket:github:owner/repo#123` or
`ticket:linear:ABC-123` — and find a ticket's releases with
`weft releases list --label`.

Already assigned a task in an initialized project? Read
`{{invoke "docs" "get" "topic" "agent-onboarding"}}` instead.

## 1. Complete one small task with the CLI

Build and install weft first (README § From source), or install a release
binary. Then run these terminal commands from the repository root you want to
work in:

```bash
weft init
weft plugin list
```

This terminal exercise is entirely CLI: it needs no MCP registration and no
dispatch, and no worker. The later sections add assistant registration and
dispatch once the task is done.

On a fresh installation, `weft-local` is the bundled storage/gates/daemon
provider. If an installed plugin supersedes it, `weft auth status` names the
plugin providing each active capability and the effective policy owner. To keep
this project on the bundled provider, disable the superseding plugin per project
and confirm the capabilities fall back:

```bash
weft config set plugins_disabled '["<plugin>"]'
weft auth status
```

The target repository is your own project, not the weft clone. To practise on a
disposable repository first, create one outside the clone and run the commands
above there:

```bash
mkdir ~/weft-practice && cd ~/weft-practice && git init
git -c user.name='Weft Practice' -c user.email=practice@example.invalid commit --allow-empty -m init
```

The `-c` options give this one commit an identity on a machine with no Git
identity configured; they change no Git configuration.

### Give the work a home

Discover existing projects first; reuse the matching one:

```
{{invoke "projects" "list"}}
{{invoke "projects" "create" "name" "\"My first project\""}}
```

Copy the returned project ID. Pass it on list/search operations. Optionally bind
this checkout to a workspace in the terminal:

```bash
weft workspace create first-use
weft workspace assign first-use <project-id>
weft workspace bind first-use
```

Explicit `project_id` works without a workspace binding.

### Create a small task

Pick a real, bounded improvement: fix a failing test, correct a small behavior,
or document one useful command. Agree on the acceptance command before coding.
For a disposable practice repository, this small documentation task works:

```
{{invoke "tasks" "create" "project_id" "\"<project-id>\"" "name" "\"Document the project purpose\"" "description" "\"Create PURPOSE.md containing First useful result.\"" "acceptance_criteria" "\"test -s PURPOSE.md && grep -q 'First useful result' PURPOSE.md\""}}
```

Expect `todo` and a task ID. A project-only task gets a Backlog journey
without requiring release planning. This intentionally small task needs no
separate design. For larger work, use `needs_design=true` and follow
`{{invoke "docs" "get" "topic" "agent-onboarding"}}`.

### Do, verify, and complete the work

The implementing agent claims the task, moves it to `in_progress`, and records
its approach immediately. Completion requires the move to `in_progress`, and
your claim expires after 30 minutes without progress:

```
{{invoke "tasks" "claim" "task_id" "\"<task-id>\"" "agent_id" "\"first-use-agent\""}}
{{invoke "tasks" "update" "id" "\"<task-id>\"" "status" "\"in_progress\""}}
{{invoke "tasks" "log_progress" "task_id" "\"<task-id>\"" "agent_id" "\"first-use-agent\"" "percentage" "0" "notes" "\"Writing the project purpose, then checking the acceptance command.\""}}
```

Continue logging progress as work advances.

Make the change, then execute the acceptance command in the repository. For the
practice task, write `First useful result` into `PURPOSE.md`, then run:

```bash
test -s PURPOSE.md && grep -q 'First useful result' PURPOSE.md
```

Exit 0 is the expected result. Inspect the file/diff as well. This is solo
work, so the agent that did it completes it; delegated work is reported to a
coordinator instead, as the claim response explains. Only after the check
passes, record actual evidence (replace the example summary with what ran):

```
{{invoke "tasks" "complete" "task_id" "\"<task-id>\"" "agent_id" "\"first-use-agent\"" "summary" "\"PURPOSE.md added; test -s and grep both exited 0; inspected the file.\""}}
{{invoke "tasks" "get" "id" "\"<task-id>\""}}
{{invoke "tasks" "list_status_history" "task_id" "\"<task-id>\""}}
```

Expect `"status":"completed"` from `get`. The status history lists
`todo` → `claimed`, `claimed` → `in_progress` and `in_progress` → `completed`,
newest first; the completion row's `change_reason` is your completion summary. When
a dispatched run completes the task, the `change_reason` begins with the run id and
the result ref, and `tasks get` reports the completing run under `completed_by_run`.
This first exercise uses verification performed by the agent. Recording an acceptance
command in a weft-local task documents the check for the implementer to run.
Use the complete action above to record the evidence with the task's completion.

For automatic execution, declare the command as an argv list under
`verification.commands` in `.weft/verification.yaml`. It runs when the
workflow invokes the `verification` gate. See “Declare a repository verification command” in
`{{invoke "docs" "get" "topic" "first-use-recipes"}}`. The verification gate
reports the command result. The acceptance gate can still report
`AC not evaluated` when it has no applicable check for the task criteria.

## 2. Register with your assistant (optional MCP)

The CLI task above is finished and verified. Register the same store with your
assistant when you want it to call Weft tools directly. This step is optional:
the CLI works without MCP, and no worker is required for the first task. Your
existing assistant does the work.

Run these from the same repository root to register a client:

```bash
weft install --client claude-code --scope project --install-db "$PWD/.weft/sdlc.db"
```

For Cursor, replace `claude-code` with `cursor`. Codex uses user-scoped config:

```bash
weft install --client codex --install-db "$PWD/.weft/sdlc.db"
```

This deliberately gives the CLI and MCP client the **same absolute database
path**. Without `--install-db`, installation defaults the MCP entry to
`~/.weft/sdlc.db`, whereas CLI commands normally use the repository's store.
For several repositories, choose a deliberate shared-store/client configuration;
a user-scoped installation changes that client's Weft entry. Do not repeatedly
repoint it while other sessions are using it.

`weft install` also records the absolute path of the running `weft` binary,
with symlinks resolved. A copy installed with `make install` stays put when you
rebuild the clone; a symlink to the clone's `./weft` means every rebuild or move
of the clone changes what the client runs. Rerun `weft install` after moving the
binary.

What to commit: `weft init` writes `.weft/.gitignore`, which keeps the live
SQLite stores, credentials and runtime state under `.weft/` out of Git while
leaving `.weft/process.yaml` and `.weft/doc-generators.yaml` shareable. Commit
`.weft/.gitignore`. Do not commit what `weft install` writes: `.mcp.json` and,
under `.claude/`, its skills, commands and `.weft-managed-index.json`. They hold
this machine's paths and install state, and a committed copy without this
machine's index is treated as user-authored, so later installs refuse to update
it. A project-scope `weft install` ends by printing the exact `.gitignore` lines
for what it wrote; add them to the repository's `.gitignore` and run
`weft install` on each machine.

Restart your assistant after registration. Installation also syncs bundled
skills into the supported client's skill directory. Restart an already-running
MCP server after a workspace rebind.

## 3. Dispatch a stored task

A stored task can be executed by a dispatch, which claims and completes the
task itself; the manual claim/update/complete loop is not needed. For a one-off
local prompt you can wait for, start with `weft tasks dispatch --help` and the
foreground recipe in
`{{invoke "docs" "get" "topic" "executor-adapters"}}`. The engine inherits the
environment you dispatch from, so `PATH` (and with it the toolchain), `TMPDIR`
and `HOME` are yours to prepare first; "Engine environment and workspace" in
`{{invoke "docs" "get" "topic" "multi-executor"}}` shows how.

Prefer foreground ad hoc dispatch, the default way to run a task: it runs the
selected workflow once in a provisioned checkout, needs no worker registration
or running daemon, and retains the result on a local branch. Choose pool
placement when many queued tasks are drained by long-lived workers, or for
push-based remote execution. Use a manual lane — you or another agent does the
work directly and records completion — for work no engine should run, or an
operator-only step. Before recommending ad hoc, check what engines the user has
installed and logged in with
`{{invoke "docs" "get" "topic" "release-planning"}}` § "Choose An Engine For Ad
Hoc Dispatch", and run the prerequisites in § "Before Your First Ad Hoc Run".

**Known limitation: dispatch does not confine the engine.** Weft does not
restrict which files the engine can read or write outside its run workspace.
The engine's own sandbox, if any, is the only limit on it. Choose an engine
whose sandbox fits your risk, or run it inside one. Never install binaries
from an engine run.

Enroll authority once for the checkout, then dispatch:

```bash
weft adhoc enroll --root <checkout>
weft tasks dispatch <task-id> --placement adhoc --root <checkout> --executor <engine> --model <model>
```

`--root` for enrollment must be an absolute existing directory; `--json` emits
the public enrollment snapshot and `--rotate` explicitly rotates the enrolled
issuer after its durable drain checks. Add `--workflow <name>` when the task has
no resolved workflow, and note that an executor may require `--model` (the `pi`
adapter, for example). The minimal stored-task form omits the defaults when they
suffice:

```bash
weft tasks dispatch <task-id> --placement adhoc --executor <engine>
```

A storage provider may require its own issuer enrollment before dispatch; see
that provider's documentation. The result lands on a local branch
`weft/lease/<id>` in the source repository. Runs never push. Inspect the branch,
run the gates, then merge or cherry-pick it through the normal review path. When
a run escalates, `weft workspace recovery-list --root <checkout>` lists retained
workspaces and read-only recovery guidance; `weft adhoc recover-binding` audits
and settles one retained task binding. Never edit runtime authority files by
hand.

When the plugin serving the `tasks` tool declares the `list_gate_evaluations`
action (as weft-local does), the run's final outcome line prints
`gate_evaluations_command` for a stored-task run. Run that command, or
`weft tasks list_gate_evaluations --task-id <id>`, to list the run's gate
evaluations and their outcomes. When the serving plugin does not declare that
action, the text outcome instead gives a hint pointing to
`weft run inspect --run-id <id>` and the JSON outcome omits
`gate_evaluations_command`; the run's gate verdicts stay readable in the
existing run output and through `weft run inspect --run-id <id>`.

#### The private ad hoc store

Ad hoc dispatch always provisions a private Git store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote destinations under cooperative
execution; it provides no network confinement. Runs never push, and the result
still lands on a local branch `weft/lease/<id>` in the source repository. See
[ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.

## 4. Choose the next benefit

Read `{{invoke "docs" "get" "topic" "first-use-recipes"}}` for:

- Two independent tasks running in parallel, with separate file ownership.
- A decision retrieved by the next session.
- A failing check, its correction, and an enforced transition binding.
- Choosing an implementation model independently of the supervisor.

## When the first run stalls

| Symptom | Next action |
|---|---|
| No Weft tools in the assistant | Check the registration and binary path; restart the assistant. Use the CLI while diagnosing. |
| CLI and MCP show different tasks | Compare their absolute database paths; use the same store and project ID. |
| `WORKSPACE_SCOPE_REQUIRED` | Pass the project ID, or create/assign/bind a workspace. A release ID is not project scope. |
| An executor was detected but nothing runs | Detection is not enablement. Read `multi-executor`; explicitly enable the chosen engine before starting a worker. |
| A claim or completion is refused | Read the reported preconditions. Release-linked work needs its release in progress. If completion reports `release_check_required`, follow the post-claim `in_progress` step above, or enter the work state required by your workflow. |

## Measuring your first run

Record setup start, tools available, task created, and first verified completion,
plus interventions and failed commands. Keep installation/build time separate
from work execution. Do not treat this small exercise as a speedup benchmark.
