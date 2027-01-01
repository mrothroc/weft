# Multi-Executor Guide

## 1. Overview

Executors are external CLI engines that run work dispatched through Weft.
Install and authenticate the engine you intend to use. `weft init` reports the
additional supported engines it detects on `PATH`; use `weft init add-executor
<name>` to enable one. An unsupported name is refused with the accepted choices.
When an adapter is installed under a binary whose name differs from the adapter
(for example, the `pi` adapter at `/usr/local/bin/pig`), name the executor and
select the adapter and binary explicitly:

```bash
weft init add-executor pig --adapter pi --binary /usr/local/bin/pig
```

`--adapter` must be a supported adapter and `--binary` must be an absolute path
to an executable file. This writes an explicit `executors:` entry carrying
`name`, `adapter` and `binary_path`, instead of adding a preset name to
`enabled_executors`. The written entry is:

```yaml
executors:
  - name: pig
    adapter: pi
    binary_path: /usr/local/bin/pig
    max_concurrent: 1
```

Live foreground ad hoc verification covers `claude` and `codex`. The `pi`
adapter was also run live on 2026-12-04, in foreground ad hoc placement with
taskless prompts, through a pi-compatible binary selected by `binary_path`; pool
placement and task-backed dispatch with `pi` are **not verified live**. `opencode`
has a built-in adapter but is **not verified live**.

## 2. Configuration: presets and explicit settings

`weft init add-executor codex` adds `codex` to `enabled_executors` in
`.weft/daemon.yaml`. That list selects a built-in preset. It does **not** expand
its model, sandbox, or concurrency settings into the file, and the file is not
an effective-configuration report.

For deliberate capacity, write an explicit `executors` entry. For example, this
complete configuration permits two concurrent Codex jobs in one worker:

```yaml
max_concurrent: 2
executors:
  - name: codex
    adapter: codex
    max_concurrent: 2
    sandbox: workspace-write
```

These are chosen settings for this example. The top-level limit caps the worker;
the executor limit caps that engine. Omitted `model` uses the engine's default,
except where a workflow stage runs on a `codex` or `pi` executor: that stage
opens a native session and needs a resolved model, so dispatch refuses with
`STAGE_MODEL_REQUIRED`, naming the stage, until one is supplied (`model` here,
`--model`, or the stage's `execution.model`).
Add `model: <available-model-id>` under the executor to choose a default, or use
`--model` on an individual dispatch. Use a model supported by your account.
Explicit `executors` entries replace the default executor list; entries from
`enabled_executors` are added only when their names are not already present.

### Engine environment

An engine inherits a small set of worker environment variables. The defaults
include `PATH`, `TMPDIR` on Unix, `LANG`, `LC_ALL`, `LC_CTYPE`,
`LC_COLLATE`, `LC_MESSAGES`, `LC_MONETARY`, `LC_NUMERIC`, `LC_TIME`,
`LC_ADDRESS`, `LC_IDENTIFICATION`, `LC_MEASUREMENT`, `LC_NAME`,
`LC_PAPER`, `LC_TELEPHONE`, and `TERM`. The Windows selection uses
`SystemRoot`, `TEMP`, and `TMP` as its platform-specific names.
The worker's native `HOME` (or `USERPROFILE` on Windows) supports file-backed
login, engine configuration, and sessions.

Each adapter has its own default provider variables.

| Adapter | Provider variables |
| --- | --- |
| Codex | `OPENAI_API_KEY`, `CODEX_API_KEY` |
| Claude | `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN` |
| OpenCode | `OPENCODE_API_KEY` |
| Pi, including Pig registered with the Pi adapter | None |
| Generic stdio, when registered by a caller | None |

The following settings require an explicit opt-in. Tools that honor XDG
settings use their normal defaults when these variables are absent.

| Variables | Effect of omission |
| --- | --- |
| `XDG_CONFIG_HOME` | Tools use their default configuration paths. On Unix, Git's usual per-user search can include `$HOME/.config/git/config` and `$HOME/.gitconfig`. |
| `XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME` | XDG-aware tools normally use `$HOME/.cache`, `$HOME/.local/share`, and `$HOME/.local/state`, respectively. |
| `XDG_RUNTIME_DIR` | Tools use their own fallback or disable features that need the session runtime directory. This variable can locate live sockets. |
| `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM`, `GIT_CONFIG_NOSYSTEM` | Git uses its ordinary global and system configuration search. A host setting that disables system config must be opted in to keep it disabled for the engine. |
| `GIT_CONFIG` | The `git config` command uses its ordinary configuration sources. |

When selected, the Git configuration variables and `XDG_CONFIG_HOME` also
reach Git preflight so it can validate the same configuration view as the
engine. Keep credential-source overrides scoped to the executors that need them.

For managed worktrees, Weft supplies `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`,
`GIT_COMMITTER_NAME` and `GIT_COMMITTER_EMAIL` directly to the engine. These
values override even explicitly allowlisted identity variables for ordinary new
commits. See [Writing the prompt](#writing-the-prompt) for the setting.

For a custom provider, engine config directory, proxy, or tool setting, add
`env_allowlist` to the named executor. The list replaces the default inherited
names. Include each runtime and provider variable the engine needs, including
`PATH` for Git workspaces. A Pi launcher that needs a provider key, custom
config directory, and alternate cache can use the following entry.

```yaml
executors:
  - name: pi
    adapter: pi
    max_concurrent: 1
    env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, GEMINI_API_KEY, PI_CODING_AGENT_DIR, XDG_CACHE_HOME]
```

Set the values in the worker's environment and restart the worker to reload its
catalogue. Foreground dispatch loads the catalogue on a new invocation.
The list accepts exact names. Ambient `WEFT_*` entries, including
`WEFT_API_TOKEN`, `WEFT_AUTH_TOKEN`, `WEFT_REFRESH_TOKEN`, `WEFT_API_KEY`,
`WEFT_TENANT_ID`, and `WEFT_TASK_TOKEN`, are reserved. Weft also reserves
forge and Git tokens, credential-source selectors such as `GH_CONFIG_DIR`,
`GCM_CREDENTIAL_STORE`, and `NETRC`, SSH-agent and askpass settings, Git
repository selectors, and `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_*`,
`GIT_CONFIG_VALUE_*`, and `GIT_CONFIG_PARAMETERS`. Weft supplies the
authorized bound task token and verified Git safeguards directly when needed.
An explicit `[]` requests a zero-entry environment and is refused when the
launch needs Git safeguards, a bound task token, or Weft-managed environment
paths.

Home files, including `~/.weft/auth.json`, remain subject to the worker account's
filesystem permissions and the engine's sandbox. The allowlist controls initial
environment inheritance.

## 3. Setup

In a Git repository with a committed baseline, save the configuration above to
`.weft/daemon.yaml`, then start a worker from that repository:

```bash
weft worker start --config "$PWD/.weft/daemon.yaml" -d
weft worker list
```

If a worker was already running, use `weft worker stop <worker-id>` and start it
again to load the new configuration. `weft worker list` reports worker identity,
location, and state with a new `EVIDENCE` column. Its stable programmatic
interface is `--output-format json` or `--json`. Use the worker configuration
for model and concurrency settings and `weft worker logs <worker-id>` to
investigate startup or dispatch problems.
For the exact built-in defaults of a source build, see `DefaultConfig()` in
`internal/daemon/config.go` and `ExecutorPreset()` in `internal/daemon/config_file.go`.

Each concurrent job needs independent files or a planned integration step. Count
actual overlapping execution in the worker logs before claiming parallelism.

## 4. Escalation Policies

Process definitions can include an `escalation:` section. Escalation rules are **capability-aware**:

- They specify the capability needed after repeated failures (for example, `debugging`).
- They do not hardcode a specific executor name.
- If no alternative executor with the required strength is available, the rule is inert.

Example:

```yaml
escalation:
  - gate: code_review
    after_attempts: 3
    need: debugging
    strategy: different_engine
    message: "Multiple revision attempts failed."
```

Supported strategy values:

- `different_engine`
- `matching_strength`
- `verification`

### When a run parks for human input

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

See `{{invoke "docs" "get" "topic" "task-lifecycle"}}` for local resolution and redispatch.

## 5. How to Send Work

<!-- weft:generated id=dispatch-interface-reference -->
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
<!-- /weft:generated id=dispatch-interface-reference -->

A stored task requires a resolved workflow in either placement. Use the active
project file, configure the project's `process_name`, or pass `--workflow`.
A missing or invalid selection returns `dispatch_workflow_required` before
admission. Dispatch resolves the workflow before applying the prerequisite
policy's force option.

### Preferred path: foreground ad hoc placement

Run a task with foreground ad hoc dispatch by default. It runs the selected
workflow once in a provisioned checkout, needs no worker registration or running
daemon, and retains the result on a local branch. Choose pool placement (Options
A and B) when many queued tasks are drained by long-lived workers, or for
push-based remote execution. Use a manual lane — you or another agent does the
work directly and records completion — for work no engine should run, or an
operator-only step.

**Known limitation: dispatch does not confine the engine.** Weft does not
restrict which files the engine can read or write outside its run workspace.
The engine's own sandbox, if any, is the only limit on it. Choose an engine
whose sandbox fits your risk, or run it inside one. Never install binaries
from an engine run.

Enroll authority once for the checkout, then dispatch a stored task:

```bash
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
through the normal review path.

#### After an interrupted or failed ad hoc run

For a stored task, `outcome=refused exit_code=2` with `PROGRESS_REPORT_REFUSED`
means the provider rejected entry into a workflow state. Check the provider's
reason, if supplied, and resolve the blocker before redispatch. If you see
`PROGRESS_REPORT_UNAVAILABLE`, the host could not confirm the state change.
Check the task before assuming the provider rejected it.

1. **List retained material.** Run `weft workspace recovery-list --root <checkout>`.
   This proves what the host can inventory: retained workspaces and any unresolved
   task binding, including its binding ID, record digest and recovery commands. An
   unavailable scan proves only that the inventory could not be read. If a
   successful scan shows no unresolved binding for this task, skip step 2 and
   use `weft tasks get` with the original task ID in step 3.
2. **Settle the binding.** Run `weft adhoc recover-binding <binding-id> --root
   <checkout> --expected-record <digest> --reason '<reason>'` using the digest
   the list reported. The digest pins the exact recorded binding and the reason is
   recorded in the audit. Successful settlement proves the retained binding is
   resolved; it does not by itself free a claim held by the provider.
3. **Check and release the claim.** Run the printed `weft tasks get` command in
   the original checkout. This proves whether the task is still claimed. If a
   claim remains, run the printed `weft tasks release` command with your own agent
   ID; release proves the stale claim is gone. Follow the provider's claim rules in
   the [retained ad hoc task binding procedure](https://github.com/mrothroc/weft/blob/main/docs/architecture/runner-contract.md#retained-ad-hoc-task-bindings).
   Stop if ownership changes.
4. **Redispatch or cancel.** With the binding settled and the claim released, run
   the ad hoc dispatch printed by `recover-binding` (or the original dispatch
   if no binding needed settlement), or cancel the task through its
   provider. A fresh dispatch proves a new reservation; it does not adopt an
   existing draft.

Runtime authority files are never edited by hand. Recovery commands are the only
supported way to settle retained authority state.

#### The private ad hoc store

Ad hoc dispatch always provisions a private Git store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote destinations under cooperative
execution; it provides no network confinement. Runs never push, and the result
still lands on a local branch `weft/lease/<id>` in the source repository. See
[ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.

### Option A: Local worker enqueue (one-off task)

With weft-local active and a worker configured, submit a prompt to the queue.
Set `project_id` to the existing project ID:

```bash
weft tasks dispatch --placement pool --prompt "Write a short repository layout summary in layout-notes.md" --project-id "$project_id" --executor claude
```

Returns immediately with the enqueued task's ID. Poll for completion:
```bash
{{invoke "tasks" "get" "task_id" "<task-id>"}}
```

**Use this for**: code review, investigation, one-off analysis, quick tasks on local workers.

### Option B: Workflow execution (multi-stage)

Send a task through a full process definition (design -> review -> implement -> code review -> complete). This still uses `weft tasks dispatch`; the worker autonomously handles each stage, including revision loops on gate rejection.

```bash
weft tasks dispatch --prompt "Implement CSV export" --project-id <project-id> --workflow software-engineering --executor claude
```

The worker drives the task through: design -> design review gate -> implementation -> code review gate -> completion. If a gate rejects, the worker revises (up to the revision budget) before escalating.

The same executor owns that whole sequence. This is the authorship-continuity rule documented in `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` and `{{invoke "docs" "get" "topic" "design-documents"}}`: choosing an executor to write the code also chooses it to claim the task, author the design, and carry the design through review.

**Use this for**: feature implementation, structured development tasks.

### Option C: Single-shot ad hoc placement

Choose foreground ad hoc for a local prompt or task whose result you can wait
for. Choose pool placement for queue acceptance and execution by a configured
worker. Cloud dispatch uses separate setup. Ad hoc dispatch has no detached mode: it always
runs in the foreground.

Start with `weft tasks dispatch --help` and `weft run --help`. From a Git
checkout with a committed baseline, run one taskless prompt:

```bash
weft tasks dispatch --placement adhoc --prompt "Write a short repository layout summary in layout-notes.md" --executor codex --root "$PWD"
```

`--root` selects the source repository. The engine runs in a separate
provisioned checkout without a worker or running daemon. Weft retains the
result branch locally without pushing it. Pass the prompt as a quoted string.
The selected executor's `execution_timeout` in `daemon.yaml` applies, with the
top-level `execution_timeout` as its fallback. For ad hoc dispatch,
`--timeout` adds one wall-clock limit across stages, attempts and gates.

A taskless prompt attaches the project's active workflow and runs from its
initial state. A project created by `weft init` normally has one
(`.weft/workflows/default.yaml`), so even a one-line prompt runs the full
software-engineering workflow and its gates. `--force` skips that automatic
selection (an explicit `--workflow` still applies); with no workflow, the guarded
flat path evaluates the configured gates.

Read the final `outcome=` value and consult the exit table in dispatch help.
For example, `completed` exits 0 and `failed` exits 5. Save `run=` (the run ID)
and, when present, the result line's repository, branch, base and head. Use
`weft run inspect --run-id "$run_id"` from the source checkout with the saved ID
to retrieve a retained engine failure. Review the base-to-head diff and rerun
the relevant acceptance checks independently before integration. Check task
completion and any gate verdicts separately from run success.

After integrating a completed ad hoc result, use `weft workspace result-branch`
to preview removal and then pass `--remove` with the displayed tip and target
OIDs. A `retention="cleanup-ready"` line reports the disposition recorded before
workspace cleanup and can still appear after the worktree has already been removed.
`ack=confirmed` acknowledges the disposition. The result branch survives
checked workspace cleanup.

Preview from the original source checkout and runtime:

```sh
weft workspace result-branch --root "$source" --run-id "$run_id" --integration-target "$target"
weft workspace result-branch --root "$source" --run-id "$run_id" --integration-target "$target" \
  --remove --expected-tip "$lease_tip" --expected-target "$target_oid"
```

Use a full local ref such as `refs/heads/main` when it contains the exact
lease tip. After a squash merge or cherry-pick, keep the lease branch or, once
you verify the integration, use `git tag "weft-integrated/$workspace_id" "$lease_tip"`
to pin the exact tip and name `refs/tags/weft-integrated/$workspace_id` as the
target. Keep the pin to preserve that history. Retain `range_completed` branches
for their handoff and avoid concurrent Git checkout or rebase on the lease ref
during removal.

See `{{invoke "docs" "get" "topic" "executor-adapters"}}` for the exit table,
JSON output and examples of retained failure inspection.

Through MCP, the same dispatch is:

```json
{"name":"daemon","arguments":{"action":"enqueue","placement":"adhoc","prompt":"Review these files","executor":"codex","root":"<source-root>"}}
```

The invocation waits for the run result. Use the reported run mode and gate
roster to see what executed.

#### Engine environment and workspace

- The default engine profile admits `PATH` and `TMPDIR` from the process
  that runs the dispatch. It also passes the worker's native `HOME` for login
  and configuration. See [Engine environment](#engine-environment) for
  per-executor overrides. To select a Go toolchain and temp directory for one
  default-profile dispatch, set the two variables when starting Weft.

  ```bash
  mkdir -p "$HOME/.cache/engine-tmp"
  PATH="/opt/go/bin:$PATH" TMPDIR="$HOME/.cache/engine-tmp" \
    weft tasks dispatch --placement adhoc --prompt "Fix the failing test" --executor pi
  ```
- The provisioned checkout is a new Git worktree of the base commit. Ignored
  and untracked build outputs from the source checkout are not there, so an
  engine that runs repository tests must build what they need first, on every
  run. For example, Weft's own repository needs `make build` to stage its
  bundled plugin binary.
- Ref observation attributes a ref change reachable only from another
  registered worktree of the same repository to that worktree, not the run, and
  names unattributed refs in its output. Objects that arrive without such
  evidence, such as a concurrent `git fetch` into the shared repository that
  brings in another actor's change to an observed destination, still escalate
  the run. See the runner contract's configured external reference
  observations.

#### Writing the prompt

A managed run's engine must commit deliverable changes locally. The bundled
weft-local completion gates require a clean committed result for those changes.
Give the engine this instruction in the brief.

> Commit deliverable changes locally on the current lease branch. Never push.
> Leave integration to the coordinator. For an artifact-only stage, leave
> declared outputs on disk without a commit.

For a validated no-change result, follow the provider's evidence procedure
without making an empty commit.

Choose a publishable name and address for both author and committer. In the
source project, run `weft config set managed.commit_identity 'Build Team <build@example.org>'`.
Add `--user` for an operator default. The project setting takes precedence.
Use `weft config unset managed.commit_identity` to restore inheritance.
With neither setting, Weft uses `Weft Engine <engine@weft.invalid>`.
Malformed values stop launch.

For one ad hoc dispatch, `--commit-identity 'Release Bot <bot@example.org>'`
or MCP enqueue `commit_identity` overrides both tiers. This applies across
the run's stages and retries. Pool workers read their own project and user
settings at startup. Restart them after edits. Pool and named placements
reject per-dispatch identity overrides.

Tell the engine never to edit pinned, snapshot, manifest or golden files, and
never to change a guard so that it passes; if a change needs that, it should
stop and report instead. A dispatched engine can otherwise treat a failing guard
as an obstacle: in one measured run, an engine deleted declarations from frozen
migration files and then rewrote their snapshot and checksum manifest so the
immutability test passed.

### Model Parameter

`--model` is optional on `weft tasks dispatch`; MCP enqueue accepts the equivalent `model` parameter for either placement.

- Use it when you need a different model than the executor's default from `daemon.yaml` for one task.
- Omit it when the executor default is fine.
- `weft tasks dispatch` forwards `--model` to the worker that runs the task.
- Ad hoc placement applies `model` to the engine instance for that invocation.

Examples:

```bash
weft tasks dispatch --prompt "Review this diff" --project-id <project-id> --executor opencode --model <available-model-id>
```

MCP enqueue with `placement=adhoc` takes the same `model` override.

### Comparison

| | Pool prompt | Pool workflow | Ad hoc placement |
|---|---|---|---|
| **Execution** | Worker | Worker | Direct shared runner |
| **Blocking** | Async | Async | Synchronous |
| **Stages** | Selected workflow or flat | Multi-stage pipeline | Selected or active workflow; flat with `--force` or when none applies |
| **Workspace** | Per lease | Per lease | Per lease |
| **Worker registration required** | Yes | Yes | No |
| **Task creation for prompts** | Yes | Yes | No |

## 6. Worker Management

### Starting a worker

```bash
cd /path/to/your/project && weft worker start
```

Each worker instance gets a unique ID. You can run multiple workers in the same directory or different directories simultaneously.

A worker drains a queue you feed explicitly (`weft tasks dispatch`, above). For dependency-driven automation instead — no manual dispatch, the scheduler computes the live task frontier and dispatches ready work itself — run `weft scheduler start` (only available when the active daemon provider advertises `daemon:scheduler-frontier`, which the local backend does). Check `weft scheduler status` to see whether it is currently running.

### Checking registered workers

```bash
weft worker list
```

Look for `alive` with `verified_local` to confirm the recorded worker
process is running. A daemon that advertises a fleet can also return rows
marked `remote_reported`, including rows with a same-host label. Use
`weft worker liveness` to inspect the queue-consumer pulse for the current
project.

### Project root routing

Tasks are routed to workers whose `project_root` label matches the dispatching session's project root. This happens automatically:

- When you dispatch a task (`weft tasks dispatch` or the MCP `daemon` tool's `enqueue` action), it is tagged with your current project root.
- Workers advertise their project root when they register.
- A dispatch is only leased by a worker with a matching project root.

If a task stays queued or unclaimed, run `weft worker liveness` from the project root to check the project's queue-consumer pulse.

### Polling for results

```bash
{{invoke "tasks" "get" "task_id" "<task-id>"}}
```
Poll again until the task is terminal, or read `weft worker logs <worker-id>` for the worker's progress.

The task reports its own lifecycle status (e.g. `todo` before a worker claims it, `in_progress` while it runs, `completed`/`cancelled` when done) — see `weft tasks get --help`.

## 7. Quick Start

Ad hoc placement needs no worker, so for a single run use the preferred
example in Step 3 and skip Steps 1-2; start a worker only for pool placement.

**Step 1**: Start a worker in the project directory:
```bash
cd /path/to/your/project && weft worker start
```

**Step 2**: Check the local worker process for `alive` / `verified_local`:
```bash
weft worker list
```

**Step 3**: Dispatch work. Prefer foreground ad hoc, which needs no worker:
```bash
# Preferred: single-shot in the foreground, without a worker:
weft tasks dispatch --placement adhoc --prompt "Write a short repository layout summary in layout-notes.md" --executor codex --root "$PWD"

# Pool prompt to a local worker:
weft tasks dispatch --prompt "Review this code" --project-id <project-id> --executor claude

# Full workflow on a worker:
weft tasks dispatch --prompt "Add CSV export" --project-id <project-id> --workflow software-engineering --executor claude
```

**Step 4**: Poll for results:
```bash
{{invoke "tasks" "get" "task_id" "<task-id>"}}
```

## 8. Troubleshooting

| Issue | Fix |
|-------|-----|
| Task stuck unclaimed | Run `weft worker liveness` from the project root to check its queue-consumer pulse |
| "executor not found" | Run `which codex` (or the executor CLI) and verify it is on `PATH` |
| Escalation not triggering | Verify process YAML includes `escalation:` and at least one configured executor has matching strength |
| Prompt runs without a workflow | The flat path uses the configured gate roster. Select a workflow to run its stage gates. |
| Worker shows no activity | Check `{{invoke "tasks" "get" "task_id" "X"}}` and `weft worker logs <worker-id>` — task may be routed to a different worker |
