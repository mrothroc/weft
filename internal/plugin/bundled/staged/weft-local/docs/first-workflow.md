# Your first enforced workflow check

<!-- weft:source-only -->
> Reading the repository source? Run `weft docs get --topic first-workflow`
> for copyable CLI commands, or request that topic through MCP for tool calls.
> The source below contains invocation templates.
<!-- /weft:source-only -->

This exercise gives a managed worker a tiny Go task and makes its build gate
catch a deliberate error before completion. Use a new disposable repository,
Go on `PATH`, a Git identity for local commits, and an authenticated Codex CLI. Worker execution uses
your model account. Substitute another supported executor if needed.

## 1. Prepare the repository

Run these shell commands in a new directory:

```bash
git init
weft init
printf 'module example.com/first-workflow\n\ngo 1.27.0\n' > go.mod
printf 'package fixture\nfunc Answer() int { return 6 * 7 }\n' > answer.go
cat > answer_test.go <<'GO'
package fixture
import "testing"
func TestAnswer(t *testing.T) {
    if Answer() != 42 { t.Fatal("want 42") }
}
GO
go test ./...
git add go.mod answer.go answer_test.go
git commit -m "Add passing workflow fixture"
```

Do not install this exercise's process over an existing project's workflow.
Create `.weft/process.yaml` with the **entire** definition below:

```yaml
process:
  name: first-workflow
  version: "1.0"
initial: in_progress
states:
  - name: in_progress
    executor_action: execute
  - name: checked
    terminal: true
    terminal_kind: success
transitions:
  - from: in_progress
    to: [checked]
gate_bindings:
  - transition: {from: in_progress, to: checked}
    gate: verification
    auto: true
gates:
  verification: {}
```

`auto: true` reserves that transition for the worker's gate evaluation. The
bundled `verification` handler runs Go build and test checks in the worker's
workspace. This exercise uses a compile error so the first rejection does not
depend on changed-package test selection.

Create `.weft/daemon.yaml`:

```yaml
max_concurrent: 1
executors:
  - name: codex
    adapter: codex
    max_concurrent: 1
    sandbox: workspace-write
```

Validate the selected process and start the worker:

```bash
weft workflow show
weft worker start --config "$PWD/.weft/daemon.yaml" -d
weft worker list
```

Confirm `workflow show` names `first-workflow` and shows the verification binding.
Look for `alive` with `verified_local` in the worker list's new `EVIDENCE`
column, and note the worker ID for logs and cleanup. The stable programmatic
interface is `weft worker list --output-format json` or `--json`. Managed work runs in a separate
workspace. Your checkout stays on its original branch.

## 2. Dispatch the deliberate failure

Create a project for this exercise and use its returned ID below:

```
{{invoke "projects" "create" "name" "\"First workflow exercise\"" "description" "\"Disposable local verification exercise\""}}
```

Dispatch from the same repository:

```bash
weft tasks dispatch --project-id <project-id> --executor codex --workflow first-workflow --prompt 'This is a deliberate gate exercise. On the first execution, change Answer in answer.go to return missingAnswer. Commit answer.go locally with the compile error in place and return the stage result. When verification reports the undefined missingAnswer, change Answer to return 42, run go test ./..., commit the fix locally and return the corrected stage result. Never push, call tasks complete, or edit tests or process configuration.'
```

The worker checks a clean, committed result. The exercise starts with `6 * 7`
so the fix to `42` leaves a change to review even against the original code.

The explicit `--workflow` enables workflow execution for this freeform prompt;
the active `.weft/process.yaml` supplies its definition. Record the task ID returned
by dispatch. The worker runs the configured check after the executor returns;
a rejection sends findings back for revision within the configured budget.

## 3. Read the evidence

Inspect these records while the worker runs and after it stops:

```
{{invoke "tasks" "get" "task_id" "\"<task-id>\""}}
{{invoke "tasks" "list_gate_evaluations" "task_id" "\"<task-id>\""}}
{{invoke "tasks" "list_status_history" "task_id" "\"<task-id>\""}}
```

For live diagnostics:

```bash
weft worker logs <worker-id>
```

Look for a `verification` evaluation with `passed: false` and the undefined
`missingAnswer` finding, followed by a later evaluation with `passed: true`.
After the pass, `tasks get` should show `status: checked` and a populated
`completed_at`. This workflow names its successful terminal state `checked`.
Compare attempt numbers and status history to establish the order.

If the agent repaired the deliberate error before returning, only a pass may
appear. That run proves successful verification, not rejection: repeat with a
fresh task and clarify that the initial error must reach the gate. If the worker
exhausts its revision budget or encounters an unavailable tool, read its findings
and escalation before proceeding; do not force the task complete. Never treat
an empty evaluation list as evidence that the check ran.

**Inspect the fix.** The final history entry records the retained local
branch and its `base_commit` and `head_commit`. Substitute those two hashes
below to see the change even after Weft removes the temporary worktree.
Then stop the exercise worker.

```bash
git diff <base_commit> <head_commit> -- answer.go
weft worker stop <worker-id>
```

To add your own checks, read `{{invoke "docs" "get" "topic" "gate-authoring"}}`.
To extend the process, read `{{invoke "docs" "get" "topic" "custom-workflows"}}`.

## Local delivery and publication limits

A managed run commits locally and delivers a retained branch. The coordinator or
operator decides how to integrate it; neither the worker nor ad hoc runner pushes
or opens a PR. The engine receives the same instruction on every invocation.
`configured_git_refs_v1` observes configured remote Git refs before/after the turn
and escalates observable changes before gates. A malicious or mistaken executor
can still publish before detection: this is not prevention.

PR-only API activity against an already-existing remote ref leaves the observed
Git facts unchanged and cannot be detected by this profile. Unconfigured/hidden
refs and transient restored writes are also outside its scope. The acceptance
fixtures separately check a disposable local hosting ledger and bare-remote receive
ledger for both real verification verdicts; those cooperative checks do not claim
universal no-PR enforcement. On a violation or uncertain postcheck, inspect the
reported retained branch/worktree and remote before authorizing further action.
