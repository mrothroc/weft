# Next steps after your first task

<!-- weft:source-only -->
> Reading the repository source? Run `weft docs get --topic first-use-recipes`
> for copyable CLI commands, or request that topic through MCP for tool calls.
> The source below contains invocation templates.
<!-- /weft:source-only -->

Start with `{{invoke "docs" "get" "topic" "first-use"}}`. These recipes build
on its initialized project, shared CLI/MCP store, and verified first task.

## Work in parallel

Choose two small tasks with independent files and acceptance commands. Record
both before dispatch, and add dependencies for work that is not independent.
Read `{{invoke "docs" "get" "topic" "agent-supervision"}}` for the handoff and
verification contract. With native subagents, each implementer claims its own
task and reports readiness; the coordinator verifies evidence and completes the
record. With a managed workflow, the worker owns stage advancement and terminal
reporting. Neither agent should force completion around its gates.

There are two ways to delegate. Your existing orchestrator can use its own
subagents, passing each the task ID, project ID, database path, file ownership,
and acceptance command. Or use Weft's managed local worker:

```bash
weft init add-executor codex
weft worker start -d
weft worker list
weft tasks dispatch <task-id> --executor codex
```

Use `alive` with `verified_local` in the worker list's new `EVIDENCE` column
to confirm the local worker process is running. For scripts, the stable
interface is `weft worker list --output-format json` or `--json`.
Use an engine you have installed and authenticated. Read
`{{invoke "docs" "get" "topic" "multi-executor"}}` for a complete configuration
that permits two concurrent jobs. The generated `enabled_executors` list selects
presets; it does not display their effective limits. Set the capacity explicitly
and restart the worker before dispatching parallel work.
Do not assume two queued tasks will overlap: worker capacity must permit it.
Managed workers use worktrees; initialize and commit a baseline in the Git
repository first. Use `weft worker logs` to diagnose a stalled worker.

Inspect `weft workflow show` before dispatch: the active project workflow wins.
Confirm its gate providers are available; a declaration is not an executable
handler. Do not disable checks just to make the example finish.

**Success:** both task records have independent evidence, their changes can be
integrated, and actual start/end records demonstrate any claimed overlap.

## Keep a decision across sessions

For a storage choice, search for prior guidance on SQLite first. If the
choice is open and the weft-sdlc helper is installed in Claude Code, use
`ask <pid> "Use SQLite? I recommend it for local work." "SQLite" "Other database"`
with the script prefix in the skill. Continue independent work and run
`check <pid>` when returning to this choice. If the operator replies in chat,
run `record <pid>` and repeat with `--settle <id> "<exact reply>"` for the
answered request and `--keep <id>` for each other pending request.

Without the helper, file `{{invoke "decisions" "request"}}` with the options
and recommendation. Keep the ID for `{{invoke "decisions" "await"}}`.
When the operator chooses SQLite with `{{invoke "decisions" "answer"}}`,
weft-local records the answer in knowledge automatically. Read back the
linked knowledge ID before citing the choice.

Start a fresh assistant session against the same store and project. Ask it to
retrieve the storage decision before proposing a database change:

```
{{invoke "knowledge" "search" "project_id" "\"<project-id>\"" "query" "\"SQLite\""}}
```

**Success:** it retrieves the decision and explains how the rationale affects
its proposal. Search makes context available; the orchestrator must consult it.
Agent-authored technical rationale belongs in the repository or design record,
not in a record falsely attributed to the human.

## Watch a check fail before trusting it

Use a disposable initialized repository for this exercise. A direct script gate
lets you prove a check before integrating it into a workflow. Create executable
`checks/purpose.sh`:

```sh
#!/bin/sh
cd "$(dirname "$0")/.." || exit 1
if ! test -s PURPOSE.md; then
  printf '%s\n' '{"type":"missing_purpose","severity":"HIGH","description":"PURPOSE.md must contain the project purpose"}'
fi
```

Run from that repository in a POSIX shell:

```bash
chmod +x checks/purpose.sh
WEFT_GATE_SCRIPT_ROOT="$PWD" weft gate run script_runner --evidence '{"script_path":"checks/purpose.sh"}'
```

With no `PURPOSE.md`, expect a rejected verdict naming `missing_purpose`.
Create a nonempty file and repeat; expect a passing verdict. Inspect the verdict
as well as the command exit status. This proves the direct check, not a managed
workflow transition. The gate refuses a script tree a non-owner could modify:
the project directory, `checks` and `purpose.sh` must be owned by you or root
and not group- or world-writable (a umask-002 shell leaves directories
group-writable; `chmod g-w` on the named component fixes it), and none may be a
symlink.

### Declare a repository verification command

In the disposable repository, save this plan as `.weft/verification.yaml`.
The bundled `weft-local` verification gate runs commands from the repository root.

```yaml
verification:
  commands:
    - [test, -s, PURPOSE.md]
```

Run the gate directly from the repository root:

```bash
weft gate run verification --evidence '{}'
```

With a nonempty `PURPOSE.md`, expect `GATE_PASSED` and “Declared verification
commands passed.” With the file missing or empty, expect `GATE_FAILED` naming
`test -s PURPOSE.md`. Run the direct check before recording completion.

Commit the declaration for managed runs. Use `git add -f -- .weft/verification.yaml`
if your `.weft/.gitignore` excludes it. A workflow that binds `verification`
uses it when the gate runs. A tier-1 `.weft/process.yaml` with a
`verification:` block takes precedence, including an empty block. The standalone
file supplies commands to the existing gate and leaves the workflow definition
in place.

Use a nonempty list of argv arrays. Each command runs directly in order, with
a five-minute timeout subject to the gate deadline. The first failure stops the
plan. An explicit plan replaces Go inference. Repositories can choose tests,
build commands, scripts, or a lint target such as `[make, lint]`. Without a
declaration the existing Go fallback applies, and no checks apply in a non-Go
repository.

For a Go repository, `weft-local` also supports `verification.go_test` in
`.weft/process.yaml`. Use it to declare your repository's Go test runner as an
argv prefix. The gate still runs `go build ./...`, selects changed packages when
it can, and appends `-v` and the package arguments to your prefix.
`verification.go_test` and `verification.commands` are mutually exclusive.
Use a positive Go duration up to 20 minutes in `verification.test_timeout` for
the candidate tests and the base rerun. The setting also works with the default
Go test runner and is incompatible with `verification.commands`. An ordered
plan accepts at most 12 commands. Weft-local rejects a test timeout with the
command and its limit. The worker sends that outcome for human review without
rerunning the gate.

When Go tests report a correctness failure and the gate has a pinned base
commit, it reruns the failing packages in a private shared clone at the base
commit.
If every failure reproduces there, `weft-local` reports a blocking
`HUMAN_DECISION` environment finding with the base commit, command, and failure
identities. New failures stay with the change. An incomplete comparison fails
closed by keeping the original failure and reporting why the comparison could
not finish.

For the full worker exercise, read
`{{invoke "docs" "get" "topic" "first-workflow"}}`. It provides a complete process,
a deliberately broken Go fixture, a dispatch prompt, and commands to inspect
rejection and recovery. For a custom CLI reviewer, bind weft-local's `script_runner`
with `script_path` and optional `args`. A bare binding is refused. See the
worked example in `{{invoke "docs" "get" "topic" "gate-authoring"}}`.

## Match the model to the task

Keep your preferred supervisor for planning and acceptance. Give a bounded
implementation task to an installed executor with a model you have access to:

```bash
weft tasks dispatch <task-id> --executor codex --model <available-model-id>
```

Replace both executor and model with your actual setup. Enable the executor
first and consult its provider for valid model IDs. One dispatched task's
workflow stays with its selected executor; this is not automatic model switching
at each stage. Your orchestrator can also select models through its own subagent
or external-agent tools while those agents use Weft's shared records.

Keep design and implementation with the same implementing agent when design is
required. The stronger supervisor checks the returned result rather than writing
a design that an unrelated context implements.

**Success:** the selected engine/model executed the task and the normal acceptance
checks passed. Compare actual provider usage and revision effort before claiming
savings; a cheaper token rate alone does not establish a cheaper finished task.
