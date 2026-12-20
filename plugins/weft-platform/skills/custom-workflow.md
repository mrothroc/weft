---
name: custom-workflow
description: >-
  Use when the user wants to define a non-SDLC weft workflow: a
  domain-specific pipeline expressed as states, transitions, plugin-owned
  gates, and execution metadata in `.weft/process.yaml`. Points the user at
  `weft docs get --topic custom-workflows` for the full schema.
---

# Authoring a custom weft workflow

Create `.weft/process.yaml` in the project root. It takes precedence over the
editable default workflow, plugin-provided workflows, and the core fallback.

## Required execution metadata

A state name alone does not make work executable. Declare behavior explicitly:

- `claimable: true` means a task may be claimed from that state.
- `claim_target` is the state entered by a successful claim.
- `executor_action` marks a work state and tells the worker what kind of action
  to execute. Without it, the runner traverses the state without invoking an
  executor.
- `terminal: true` stops a workflow run at that state.
- Every terminal state must also declare `terminal_kind: success` or
  `terminal_kind: failure`.

Universal transitions are installed only from non-terminal states. An explicit
outbound transition from a terminal state remains legal and can model a
deliberate reopen/retry path.

### Stored-task compatibility

`weft workflow show` and dispatch check the selected workflow with the storage
provider when it advertises `storage:task-workflow-validation-v1`. With
weft-local, a work state such as `running` can leave a stored task in
`in_progress`. Completion needs a reachable, nonterminal `in_progress` state
and a legal success target. A `status_projection` on a route alone cannot
supply the missing state.

If you see `workflow_status_unmappable`, rename the work state to
`in_progress` and update its references, or keep the work name and add a
reachable `in_progress` state with a legal transition to success. Run
`weft workflow show` again. Dispatch refuses incompatible stored tasks
before launching an engine, even with `--force`. Taskless ad hoc execution
does not require a storage mapping.

## Complete runnable example

```yaml
process:
  name: experiment
  version: "1.0"
  description: GPU experiment lifecycle with repository verification

states:
  - name: queued
    claimable: true
    claim_target: running
  - name: running
    executor_action: run_experiment
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
  - name: failed
    terminal: true
    terminal_kind: failure

initial: queued

transitions:
  - from: queued
    to: [running]
  - from: running
    to: [in_progress, failed]
  - from: in_progress
    to: [completed, failed]

universal_transitions: [failed]

gate_bindings:
  - transition: {from: running, to: in_progress}
    gate: verification
    auto: true

preconditions: []

gates:
  verification: {}

hints:
  transition.running: >-
    Experiment work started for task {task_id}.
  transition.in_progress: >-
    Repository verification passed.
  transition.completed: >-
    Experiment completed.

params:
  claim_timeout: 60m
  max_attempts: 2
  poison_task_escalation: false
```

## Schema essentials

- `process.name`: workflow identifier.
- `states`: at least two uniquely named states.
- `initial`: a declared, non-terminal state.
- `transitions[].to`: a list, even for a single target.
- `universal_transitions`: targets reachable from every non-terminal state.
- `gate_bindings`: attach plugin-owned gates to exact edges.
- `preconditions`: boolean checks supplied by the active plugin.
- `params.claim_timeout` and `params.max_attempts`: worker limits.

Every state must be reachable from `initial`. Gate bindings and preconditions
must reference declared edges, and every bound gate name must also appear in
the `gates` map.

## Gate declarations

Custom process files select a runtime gate with an empty mapping:

```yaml
gates:
  verification: {}
```

Non-empty declarative bodies (`deterministic`, `stochastic`, `dimensions`,
`threshold`, or script fields) are rejected because the runtime does not
execute them. The active plugin must implement the named gate. See `weft docs
get --topic gate-authoring`.

`auto: true` is the enforcing form: direct transition requests are refused and
the workflow runner advances only after the gate passes. `auto: false` is
advisory for direct/manual transitions; requesting the edge neither runs nor
requires the gate.

## Hints

The automatic transition path resolves `transition.<target-state>` hints with
`{task_id}` interpolation:

```yaml
hints:
  transition.running: "Task {task_id} entered the running state."
```

Other arbitrary hint keys are stored and can be resolved explicitly by code,
but there is no general event dispatcher for `task.create`,
`<gate>.approved`, `<gate>.needs_revision`, or `transition.failed`. Do not rely
on those keys firing automatically.

## Validation and hand-off

1. Save the file as `.weft/process.yaml`.
2. Run `weft workflow show` from the project. The command uses the same
   file-precedence order and validates before printing.
3. Confirm the active plugin supplies every gate and precondition named by the
   process.
4. Read `weft docs get --topic custom-workflows` for the complete reference.
