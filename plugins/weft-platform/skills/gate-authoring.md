---
name: gate-authoring
description: >-
  Use when the user wants to attach a quality check, approval, validation,
  or policy gate to a weft workflow. Explains the executable plugin-owned
  gate contract, transition bindings, auto semantics, and the confined
  script_runner protocol. Points the user at `weft docs get --topic
  gate-authoring` for the full reference.
---

# Authoring a workflow gate

Gates are executable capabilities supplied by the active runtime plugin. A
custom `.weft/process.yaml` selects those capabilities by name; it does not
implement a new gate in YAML.

## The executable shape

Declare each plugin-owned gate with an empty mapping, then bind it to a
transition:

```yaml
gate_bindings:
  - transition: {from: implementing, to: verified}
    gate: verification
    auto: true

gates:
  verification: {}
```

Non-empty gate bodies in `.weft/process.yaml` are rejected. In particular,
these keys are not a custom-gate implementation surface:

- `deterministic`
- `stochastic`
- `dimensions`
- `threshold`
- `type`, `command`, `args`, and `timeout`

At loader tiers 2–4 (`.weft/workflows/default.yaml`, plugin-provided workflows,
and the core default), deterministic names, dimensions, and thresholds are
validated metadata, not executable checks. A non-empty stochastic list for
`acceptance_check` enables its local stochastic verifier; endpoint/regime
values do not select its routing. `type`, `command`, `args`, and `timeout` are
no longer fields of the gate declaration at all; they are ignored as unknown
keys at those tiers. See ADR 0004
(`docs/adr/0004-gate-configuration-contract.md`) for the compatibility decision.

## Gates supplied by weft-local

The bundled local plugin exposes these protocol gates:

<!-- weft:generated id=runtime-gates-skill -->
| Gate | Type | Purpose |
|---|---|---|
| `verification` | deterministic | Run repository build/test verification. |
| `acceptance_check` | deterministic | Check for workspace changes and overlap with file paths named in acceptance criteria. |
| `plan_structure` | deterministic | Check plan document structure. |
| `design_completeness` | deterministic | Check design document completeness. |
| `docs_current` | deterministic | Verify every registered generated Markdown region. |
| `stochastic_evidence` | stochastic | Require a non-empty evidence value. |
| `script_runner` | deterministic | Execute a confined script through the direct gate protocol. |


Worker input compatibility (not a guarantee of PASS):

- `verification`: supports standard worker context.
- `acceptance_check`: supports standard worker context.
- `plan_structure`: refused on selected worker-path bindings: requires the canonical six document sections with nonempty content; worker context supplies no sections.
- `design_completeness`: refused on selected worker-path bindings: requires the canonical six document sections with substantive content; worker context supplies no sections.
- `docs_current`: supports standard worker context.
- `stochastic_evidence`: refused on selected worker-path bindings: requires a nonblank evidence string; worker context has no defined source.
- `script_runner`: refused on selected worker-path bindings: requires caller-supplied script_path; worker context supplies none.
`script_runner` output contract: stdout must contain only JSON Lines findings; diagnostics go to stderr; the previous runner discarded stdout.
<!-- /weft:generated id=runtime-gates-skill -->

Other plugins may provide other names. `bundle.gates` is the active static
inventory used for authoring validation; declarations do not supply executable
implementations. An executable provider must implement and advertise the
runtime `gates` component.

## Managed completion evidence

Use the evidence contract of the selected gates. The host supplies
`workspace_managed` and `workspace_snapshot` in `WorkflowGateInput` for
managed runs. The snapshot records whether the worktree is dirty and identifies
the result branch, pinned allocation base and head commit. A managed producer
with a missing snapshot needs recovery before gate evaluation.

If weft-local supplies the completion gates, see
`weft docs get --topic weft-local:managed-completion-evidence` for the
accepted evidence and a submission example.

## `auto` semantics

`auto` controls enforcement on a directly requested transition:

- `auto: true` marks an auto-gated transition. A direct transition request is
  refused; the workflow runner evaluates the gate and advances only after it
  passes.
- `auto: false` is advisory on the direct/manual transition path. A manual
  request does not execute or require the gate. The worker workflow still
  evaluates a gate it encounters after a work state so it can collect findings
  and drive its revision loop.

Do not use `auto: false` when the transition must be impossible without a
passing verdict. Use `auto: true` for enforcement.

## Script runner protocol

`script_runner` is invoked directly through the `gates.evaluate` component
with evidence JSON shaped as follows:

```json
{
  "script_path": "checks/check_accuracy.py",
  "args": ["--threshold", "0.95"]
}
```

Set `WEFT_GATE_SCRIPT_ROOT` before starting weft. Relative paths resolve below
that root, and absolute or symlinked paths must resolve inside it. The script
must exist and be executable. An unset root fails closed.

Stdout is strict JSON Lines. Every non-empty line requires `type` or `code`, a
non-empty `description`, and one of `CRITICAL|HIGH|MEDIUM|LOW|INFO` in
`severity`; optional `file`, `id`, and `recommendation` context is retained in
the violation description. Findings preserve their severity and reject the
gate. Exit 0 with no findings passes.

Execution failure, cancellation, oversized output, and malformed JSONL become
one synthetic CRITICAL violation. Output capture is bounded, and
`core/execproc` kills the full process group on cancellation. A YAML `timeout`
field remains unsupported in custom-process gate declarations; the direct
request context supplies the deadline.

Compatibility: stdout that is not JSON Lines makes the gate fail closed with
`script_output_invalid`. Existing scripts printing diagnostics to stdout must
move them to stderr or emit finding JSONL. The generated script contract
sentence above also appears in the error text.

## Scoring

The active plugin owns scoring policy. Provider-workflow dimension and
threshold metadata do not construct weighted gates in the host; consult the
provider implementation before relying on a score or threshold.

## Worked custom workflow fragment

```yaml
states:
  - name: implementing
    executor_action: implement
  - name: verified
  - name: completed
    terminal: true
    terminal_kind: success

initial: implementing

transitions:
  - from: implementing
    to: [verified]
  - from: verified
    to: [completed]

universal_transitions: []

gate_bindings:
  - transition: {from: implementing, to: verified}
    gate: verification
    auto: true

gates:
  verification: {}
```

## Hand-off

1. Save the process as `.weft/process.yaml`.
2. Run `weft workflow show`. It resolves `.weft/process.yaml` first and returns
   parsing or validation failures instead of printing an unrelated workflow.
3. Confirm the active plugin implements every bound gate name.
4. Read `weft docs get --topic gate-authoring` for the protocol reference.
