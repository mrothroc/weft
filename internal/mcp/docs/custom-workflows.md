# Custom Workflows

Define a custom state machine in `.weft/process.yaml`. Runtime resolution is:

1. `.weft/process.yaml`
2. `.weft/workflows/default.yaml`
3. a process supplied by the active plugin
4. the core `default` fallback

## Dispatching the active workflow

`weft tasks dispatch <task> --executor <executor>` resolves the same four
workflow tiers listed above. The file tiers share their loader with
`weft workflow show`; the dispatched lease preserves the selected file's YAML
byte-for-byte, including comments and formatting.

When either file tier exists, that file is the active workflow. Omit
`--workflow` to select it, or pass its `process.name`. Any other name, including
`default` or a plugin pattern name, produces a collision error naming the
requested process, active file, and active process. File changes are visible
on the next dispatch, including through a long-lived MCP server.

Stored tasks require a resolved workflow for pool and ad hoc dispatch. Without an
active file, omitted `--workflow` uses the task project's `process_name` when
configured. Explicit names retain plugin-pattern and core `default` resolution
when no file is active. If resolution fails, dispatch returns
`dispatch_workflow_required` before admission.

> Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again.

Use `.weft/process.yaml` or `.weft/workflows/default.yaml` to provide an active
file. For a stored task, `--force` reaches prerequisite policy after workflow
resolution.

`daemon redispatch` resumes through the same active-file-then-project-process selection, preserving the escalation's workflow state.

### Running once in the foreground

```sh
weft tasks dispatch <task-id> --placement adhoc --executor pi --model <model>
weft tasks dispatch --placement adhoc --executor pi --prompt "Investigate this checkout"
```

Pool is the default placement. Adhoc waits for the same selected workflow in a
provisioned checkout and streams each acknowledged state and gate evaluation.
Taskless prompts create no task and require no SDLC plugin or project ID.
`--root` selects the source for the provisioned checkout. For taskless ad hoc
prompts, `--force` skips automatic selection and an explicit workflow still
applies. A taskless prompt in an initialized project otherwise runs the active
workflow and prints `mode="workflow"`. Flat prompt execution, with no workflow
selected, prints `mode="no-workflow"` and the actual gate roster, including an
empty roster.

Use the final `outcome=` token for scripts. Confirmed completion exits 0,
interruption exits 130, and code 4 is unassigned. See
`{{invoke "docs" "get" "topic" "executor-adapters"}}` for the complete exit table,
provider-delivery precedence and retained-result contract. The result branch
must be integrated separately; dispatch performs no push or merge.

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

## Runnable process example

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
  transition.running: "Task {task_id} entered the running state."
  transition.in_progress: "Repository verification passed."
  transition.completed: "Experiment completed."

params:
  claim_timeout: 60m
  max_attempts: 2
  poison_task_escalation: false
```

## State metadata

- `claimable: true` allows a task to be claimed from the state.
- `claim_target` is the state entered by a successful claim.
- `executor_action` marks a work state. Without it, the worker does not invoke
  an executor while traversing the state.
- `terminal: true` stops a workflow run.
- A terminal state must declare `terminal_kind: success` or
  `terminal_kind: failure`.

Terminal states do not receive implicit outbound edges from
`universal_transitions`. Explicit outbound edges remain authoritative and may
be used for deliberate reopen/retry behavior.

## Structural rules

- `initial` must name a declared, non-terminal state.
- `transitions[].to` is always a list.
- Every state must be reachable from `initial`.
- A gate binding or precondition must refer to a declared transition.
- Every bound gate must also appear in `gates`.
- Dimension and threshold validation still applies to bundled provider
  workflows that carry provider-owned gate metadata.

## Gates

In a custom process, declare a plugin-owned gate with an empty mapping:

```yaml
gates:
  verification: {}
```

Non-empty gate bodies in `.weft/process.yaml` are rejected. `deterministic`, `stochastic`,
`dimensions`, `threshold`, `type`, `command`, `args`, and `timeout` do not
configure executable gates from `.weft/process.yaml`. The active plugin owns
the implementation. See `{{invoke "docs" "get" "topic" "gate-authoring"}}`.

- `auto: true`: direct transition requests are refused; the workflow runner
  evaluates the gate and advances on a passing or explicitly not-applicable result.
- `auto: false`: advisory on direct/manual transitions; the request neither
  runs nor requires the gate.

<!-- weft:generated id=gate-binding-policy-doc -->
On `gate_bindings`, `allow_unresolved: "<reason>"` requires a nonblank string reason
and permits a name missing from static inventory without implementing the gate.
`on_unavailable` accepts exactly `escalate | fail | pass | allow_if_unresolved`; absent means `escalate`.
Any other value (blank, null, non-string, or unknown) is a parse error.
<!-- /weft:generated id=gate-binding-policy-doc -->

Worker policy `allow_if_unresolved` passes only when neither active owner declares
the gate (`unresolved`); a declared evaluator failure (`unavailable`) escalates.
A failed fallback to a review provider for an undeclared name remains unresolved.
Existing pass/fail/escalate are reason-agnostic. Audit outcome remains unavailable,
with `unavailability_class`, unchanged `unavailable_reason`, and effective
`policy_action`. Authoring-only `allow_unresolved` does not waive runtime failures.
Malformed results and cancellation remain hard errors outside this policy.

## Repository verification commands

The weft-local `verification` gate reads `verification.commands` from the
repository's committed `.weft/verification.yaml` during managed runs. A tier-1
`.weft/process.yaml` with a `verification:` block takes precedence as a whole,
including an empty block. A custom workflow still needs a
`gates.verification: {}` declaration and a binding to invoke the gate.

```yaml
verification:
  commands:
    - [./scripts/check-docs, "docs with spaces"]
    - [make, lint-docs]
```

Each entry is a nonempty argument list with an executable first. Arguments must
be strings. Commands run in order from the execution root with a five-minute
timeout per command, subject to the outer gate deadline. The evaluator invokes
each executable directly and stops at the first failure. Error messages identify
the file and distinguish YAML syntax from an invalid command declaration.

The standalone file requires a nonempty list. An omitted declaration or an
empty list in the tier-1 workflow selects the built-in Go checks when the root
contains `go.mod`. With neither, the gate reports `not_applicable` and the
workflow can continue.

## Preconditions

Preconditions are boolean checks supplied by the active plugin. They run before
gate binding checks on a requested edge and fail closed when evaluation cannot
be performed.

## Hints

The automatic transition path resolves only `transition.<target-state>` with
`{task_id}` interpolation. Other keys are retrievable explicitly, but there is
no generic event dispatcher for `task.create`, `<gate>.approved`,
`<gate>.needs_revision`, or `transition.failed`.

## Validate the active workflow

```bash
weft workflow show
```

The command resolves `.weft/process.yaml` first, validates it, and returns the
actual parse/validation error instead of printing a lower-priority workflow.
