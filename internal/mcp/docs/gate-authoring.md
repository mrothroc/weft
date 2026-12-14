# Gate Authoring

Gates are executable capabilities supplied by the active runtime plugin. A
custom `.weft/process.yaml` selects a gate by name and binds it to a
transition; YAML does not implement a new gate.

## Custom process shape

```yaml
gate_bindings:
  - transition: {from: implementing, to: verified}
    gate: verification
    auto: true

gates:
  verification: {}
```

`.weft/process.yaml` rejects non-empty gate bodies. The fields
`deterministic`, `stochastic`, `dimensions`, `threshold`, `type`, `command`,
`args`, and `timeout` are not executable custom-gate configuration.

At loader tiers 2–4 (`.weft/workflows/default.yaml`, plugin-provided workflows,
and the core default), deterministic names, dimensions, and thresholds are
validated metadata, not executable checks. A non-empty stochastic list for
`acceptance_check` enables its local stochastic verifier; endpoint/regime
values do not select its routing. `type`, `command`, `args`, and `timeout` are
no longer fields of the gate declaration at all; they are ignored as unknown
keys at those tiers. See ADR 0004
(`docs/adr/0004-gate-configuration-contract.md`) for the compatibility decision.

## weft-local runtime gates

<!-- weft:generated id=runtime-gates-doc -->
| Gate | Type | Purpose |
|---|---|---|
| `verification` | deterministic | Run repository build/test verification. |
| `acceptance_check` | deterministic | Check for workspace changes and overlap with file paths named in acceptance criteria. |
| `plan_structure` | deterministic | Check plan document structure. |
| `design_completeness` | deterministic | Check design document completeness. |
| `docs_current` | deterministic | Verify every registered generated Markdown region. |
| `stochastic_evidence` | stochastic | Require a non-empty evidence value. |
| `script_runner` | deterministic | Execute a confined script with direct evidence or a validated workflow binding. |


Worker input compatibility (not a guarantee of PASS):

- `verification`: supports standard worker context.
- `acceptance_check`: supports standard worker context.
- `plan_structure`: refused on selected worker-path bindings: requires the canonical six document sections with nonempty content; worker context supplies no sections.
- `design_completeness`: refused on selected worker-path bindings: requires the canonical six document sections with substantive content; worker context supplies no sections.
- `docs_current`: supports standard worker context.
- `stochastic_evidence`: refused on selected worker-path bindings: requires a nonblank evidence string; worker context has no defined source.
- `script_runner` requires a validated binding with `script_path` and optional `args`. A bare binding is refused.
`script_runner` output contract: stdout must contain only JSON Lines findings; diagnostics go to stderr; the previous runner discarded stdout.
<!-- /weft:generated id=runtime-gates-doc -->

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

If weft-local supplies the completion gates, read
`{{invoke "docs" "get" "topic" "weft-local:managed-completion-evidence"}}`
for the accepted evidence and a submission example.

When weft-local confirms workspace changes and has no eligible path to compare
or behavioral verdict to report, `acceptance_check` returns `not_applicable`
with the reason “AC not evaluated.” The workflow can continue past that gate.
Managed workflow completion still requires an evaluated pass from an applicable
gate, such as `verification` with declared `verification.commands`.

## Binding semantics

- `auto: true`: a direct transition request is refused. The workflow runner
  evaluates the gate and can advance on a pass, an explicit `not_applicable`
  verdict, or a continuation allowed by the binding's `on_unavailable` policy.
- `auto: false`: advisory on the direct/manual path. The transition request
  neither runs nor requires the gate. A worker run still evaluates a gate it
  encounters after a work state so findings can drive its revision loop.

Use `auto: true` to require the runner to handle the gate on this transition.

## Script runner protocol

For a standalone weft-local `script_runner` check, send the following evidence
to `gates.evaluate`.

```json
{
  "script_path": "checks/check_accuracy.py",
  "args": ["--threshold", "0.95"]
}
```

Set `WEFT_GATE_SCRIPT_ROOT` before starting weft. Relative paths resolve below
that root. Absolute paths must stay inside it. Only the configured root itself
may be a symlink. The script must exist and be executable. An unset root
fails closed.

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

### Gate a transition with a CLI reviewer

With weft-local, merge these entries into the active workflow. Use the names
of your own states. Keep other required gates on the transition.

```yaml
gates:
  script_runner: {}
gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: script_runner
    auto: true
    script_path: checks/review-python
    args: ["--select", "F"]
    on_unavailable: escalate
```

`args` is an optional list of literal strings. There is no shell expansion.
Unknown options, including `protocol`, are refused. On a full run, place the
script first among automatic gates on a non-work edge. The dispatch client
and executing worker both validate the binding before running the stage.

Install Python 3 and Ruff on the trusted PATH of each host. Save this adapter
as `checks/review-python` under an operator-controlled `WEFT_GATE_SCRIPT_ROOT`
outside the checkout. Set the script and private directories to mode `0700`.
Export the root before starting the dispatch client, MCP, daemon or worker.
The script runs from its installation directory and receives the admitted
workspace in `WEFT_GATE_WORKSPACE`. Only expose trusted scripts that safely
handle workflow arguments and untrusted project files.

```python
#!/usr/bin/env python3
import json
import os
import subprocess
import sys

# Only these policies are exposed to workflow authors.
if sys.argv[1:] not in ([], ["--select", "F"]):
    sys.exit("unsupported review arguments")
cmd = ["ruff", "check", "--isolated", "--no-cache", "--output-format", "json"]
result = subprocess.run(cmd + sys.argv[1:] + ["."],
                        cwd=os.environ["WEFT_GATE_WORKSPACE"],
                        stdout=subprocess.PIPE, check=False)
if result.returncode not in (0, 1):
    sys.exit("review command failed")
rows = json.loads(result.stdout)
if not isinstance(rows, list) or bool(rows) != (result.returncode == 1):
    sys.exit("inconsistent review result")
messages = []
for row in rows:
    if not isinstance(row, dict) or not isinstance(row.get("message"), str) or not row["message"].strip():
        sys.exit("invalid review finding")
    messages.append(row["message"])
for message in messages:
    print(json.dumps({"severity": "HIGH", "message": message}))
```

A bound script can use the full format above or print one JSON object per
line with exactly `severity` and `message`, such as
`{"severity":"HIGH","message":"Undefined name x"}`. Each message becomes a
`script_finding` violation and rejects this attempt. A clean review prints
nothing and exits zero. Invalid reviewer output fails the adapter.

Check `weft workflow show`. Try fresh tasks with
`weft tasks dispatch "$TASK" --placement adhoc --executor "$ENGINE"` and
`weft tasks dispatch "$OTHER_TASK" --placement pool`. Inspect
`tasks list_gate_evaluations` for the selected transition.

## Scoring

The active plugin owns scoring policy. Provider-workflow dimension and
threshold metadata do not construct weighted gates in the host; consult the
provider implementation before relying on a score or threshold.

Validate the active process and read it back with:

```bash
weft workflow show
```
