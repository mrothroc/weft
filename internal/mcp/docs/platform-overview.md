# Platform Overview

Weft is a general-purpose AI agent orchestration platform. It provides four composable primitives — workflows, gates, executors, and plugins — that work together to automate any domain. The default installation includes an SDLC workflow (software engineering lifecycle), but the platform is domain-agnostic.

## Core Primitives

### Workflows

A workflow is a YAML state machine that defines the lifecycle of a unit of work. Each workflow has:

- **States** with optional `terminal: true` flag; terminal states must declare `terminal_kind: success|failure`
- **Transitions** defining which state changes are allowed
- **Gate bindings** that run quality checks before transitions
- **Hints** that guide agents through the workflow

Create `.weft/process.yaml` to define a custom workflow for any domain. The platform resolves workflows in priority order: `.weft/process.yaml` > `.weft/workflows/default.yaml` > plugin-provided > core default.

```yaml
# Example: ML experiment lifecycle
process:
  name: experiment
states:
  - name: designed
  - name: validated
  - name: submitted
  - name: running
  - name: completed
    terminal: true
    terminal_kind: success
  - name: failed
initial: designed
transitions:
  - from: designed
    to: [validated]
  - from: validated
    to: [submitted, designed]
  - from: submitted
    to: [running, failed]
  - from: running
    to: [completed, failed]
  - from: failed
    to: [designed]
```

See `{{invoke "docs" "get" "topic" "custom-workflows"}}` for the complete YAML schema.

### Gates

Gates are quality checks that run before state transitions. The active plugin supplies their implementation and verdict.

- **Deterministic gates** run locally (compiled checks like structural validation, static analysis)
- **Stochastic gates** may use plugin-provided external evaluators; the bundled stochastic_evidence gate only checks for a non-empty evidence string and does not invoke an AI judge. When a gate's evaluator cannot answer, the binding's `on_unavailable` policy decides the outcome: the accepted values and the default are generated from `core/process` into `{{invoke "docs" "get" "topic" "custom-workflows"}}`; read them there rather than from prose. The policy is reason-scoped — a name absent from both active inventories is class `unresolved`, while a declared evaluator that fails to answer is class `unavailable`, and the two can be treated differently. This includes acceptance_check's opt-in stochastic verifier. Audit outcome remains unavailable even for a policy pass.
- **Script gates** use the direct plugin protocol described in the catalog below; workflow YAML does not implement scripts.

<!-- weft:generated id=runtime-gates-overview -->
Plugin-owned implementations are selected by name; a custom `.weft/process.yaml` declares an empty gate mapping and binds it to a transition:

```yaml
gates:
  verification: {}
gate_bindings:
  - transition: {from: running, to: completed}
    gate: verification
    auto: true
```

The weft-local direct gate protocol advertises:

| Gate | Type | Purpose | Evidence contract |
|---|---|---|---|
| `verification` | deterministic | Run repository build/test verification. | Runs local build/test policy; INFO environment findings may accompany a pass. Does not verify every module in a multi-module workspace. |
| `acceptance_check` | deterministic | Check workspace changes, named paths and Go tests in acceptance criteria. | Checks for a nonempty diff and overlap with named paths. Runs local go test packages and exact TestName checks in the admitted workspace with a shared five-minute budget. This executes repository code. Unsupported commands are labeled not_applicable. With changes and no applicable checks, reports not_applicable (AC not evaluated) without pass evidence. |
| `plan_structure` | deterministic | Check plan document structure. | Missing/empty sections are findings, not malformed input. Worker context supplies no plan sections. |
| `design_completeness` | deterministic | Check design document completeness. | Structural completeness only, not design approval; each required section must contain at least 10 characters. Worker context supplies no design sections. |
| `docs_current` | deterministic | Verify every registered generated Markdown region. | Accepts standard WorkflowGateInput context; {} uses the plugin project root. A supplied root must be a nonblank absolute existing directory admitted by the review-root allowlist (project root, review_roots, or linked worktree), or an exact host-attested ephemeral lease root verified through the separate live host channel. Evidence cannot mint an attestation. Attestations expire with lease authority and are invalidated by settlement, loss, abort or worker death; retained directories confer no authority. Unattested outside roots are refused; deliberately configured review_roots remain available for standalone checks. Admission permits generator execution in that workspace. Non-managed verdicts remain standalone checks. Does not establish currency of unregistered prose. |
| `stochastic_evidence` | stochastic | Require a non-empty evidence value. | Checks only for a non-empty evidence string; does not invoke an LLM or verify the evidence claim. Workflow context carries no evidence string and produces a missing_evidence finding. |
| `script_runner` | deterministic | Execute a confined script with direct evidence or a validated workflow binding. | Requires WEFT_GATE_SCRIPT_ROOT and script_path, with optional args. Bound scripts receive WEFT_GATE_WORKSPACE and may also emit severity and message per line. stdout must contain only JSON Lines findings; diagnostics go to stderr; the previous runner discarded stdout. |

Worker input compatibility (not a guarantee of PASS):

- `verification`: supports standard worker context.
- `acceptance_check`: supports standard worker context.
- `plan_structure`: refused on selected worker-path bindings: requires the canonical six document sections with nonempty content; worker context supplies no sections.
- `design_completeness`: refused on selected worker-path bindings: requires the canonical six document sections with substantive content; worker context supplies no sections.
- `docs_current`: supports standard worker context.
- `stochastic_evidence`: refused on selected worker-path bindings: requires a nonblank evidence string; worker context has no defined source.
- `script_runner` requires a validated binding with `script_path` and optional `args`. A bare binding is refused.
<!-- /weft:generated id=runtime-gates-overview -->

For managed runs the host provides a validated workspace snapshot with the
retained branch, allocation base and head. The selected gates determine the
evidence they require for completion. For weft-local completion gates, see
`{{invoke "docs" "get" "topic" "weft-local:managed-completion-evidence"}}`.

Custom gate authoring has separate limits.
Weighted-dimension custom gates are not reachable from `.weft/process.yaml`,
and the host does not construct them from provider workflow metadata either.
The worker no longer has a pass-through fallback: it routes each bound gate by
declaration (local gate, then the active review owner's declared names over
`review.evaluate`, then the active gates owner's catalog names over `gates.evaluate`)
and returns a typed unavailable error otherwise, to which the binding's
`on_unavailable` policy applies (ADR 0010 and ADR 0011).
See ADR 0004 (`docs/adr/0004-gate-configuration-contract.md`) for the compatibility
decision across loader tiers, including the retained acceptance verifier opt-in.

See `{{invoke "docs" "get" "topic" "gate-authoring"}}` for configuration details.

### Foreground and pool placement

`weft tasks dispatch <task-id> --placement adhoc --executor pi --model <model>`
runs the selected workflow once in the CLI process through the shared dispatch
service. The default `--placement pool` queues work. Foreground execution needs
no running daemon, worker registration, control-plane connection or worker
credential. `--prompt <text>` replaces the task ID without creating a task or
requiring an SDLC plugin. Engines work in provisioned checkouts; `--root` selects
the source context.

States, gate evaluations and typed findings stream to the terminal. Final mode
and gate roster disclose true workflow absence. The retained local result names
repository, branch, base and head; integrating it is a separate operation.
SIGINT cancels and joins the engine process tree, with recovery material retained
when required. The primary script contract is the final `outcome=` token.
Secondary codes are completed=0, gate_refused=1, refused/infrastructure_error=2,
escalated=3, **4 unassigned**, failed/execution_timeout/run_timeout/engine_rate_limited/engine_unauthenticated=5, lease_lost=6,
recovery_required=7, delivery_unconfirmed=8, interrupted=130. Delivery uncertainty
precedes recovery and cancellation; a confirmed provider terminal report remains
confirmed even if presentation fails. See
`{{invoke "docs" "get" "topic" "executor-adapters"}}` for the full contract.

### Executors

Executors are external processes that do the actual work. The daemon dispatches tasks to executors and collects results. Built-in adapters:

- `claude` — Claude Code CLI
- `codex` — OpenAI Codex CLI
- `opencode` — multi-provider models
- `pi` — multi-provider models

An executor must use one of those adapters. Naming any other adapter (for
example `gemini`, which older docs listed, or `stdio`) cannot run: the shipped
host registers no factory for it, so the worker skips that executor at load. Custom adapters
are not currently pluggable — the `internal/executor/stdio` package implements
the executor JSON protocol but is not wired into the host registry.

See `{{invoke "docs" "get" "topic" "executor-adapters"}}` for the JSON protocol spec.

### Plugins

Plugins extend the platform with domain-specific functionality. Each plugin is a binary that communicates over stdio and provides components:

- **Storage** — where data lives (SQLite, BigQuery, custom)
- **Gates** — plugin-owned executable checks
- **Resources** — queryable data (knowledge graph, search)
- **Workflows** — domain-specific state machines
- **Tools** — MCP tools that agents interact with (declared in `bundle.tools`)
- **Docs** — documentation topics for `weft docs`

Plugins declare their tools in `plugin.yaml` under `bundle.tools`. Core registers them dynamically — agents see plugin-provided tools alongside platform tools with no distinction:

```yaml
# plugin.yaml — domain plugin declares its own tools
bundle:
  tools:
    - name: experiments
      description: "Manage ML experiments"
      schema:
        type: object
        properties:
          action:
            type: string
            enum: [list, create, get, submit]
          name:
            type: string
```

The weft-local plugin provides SQLite storage and the SDLC tools (projects, tasks, releases, etc.). Additional plugins can add capabilities such as remote storage, AI reviews, and authentication. Install additional plugins via `weft plugin install <name>`.

## Example: Non-SDLC Workflows

### ML Experiment Pipeline

An ML team could extend the platform using the same primitives. Domain checks require plugin implementations; these are design examples, not YAML-configurable gates:

| Platform primitive | SDLC use | ML experiment use |
|---|---|---|
| Workflow states | todo → claimed → in_progress → completed | designed → validated → submitted → running → completed |
| Plugin extension to implement | structural design check | forward pass + param budget check |
| Executor | Claude/Codex CLI | RunPod GPU job submission |
| Hints | "Run code review before completing" | "Enqueue the run for a GPU worker with `{{invoke "daemon" "enqueue"}}`" |

### Data Pipeline

A data engineering team:

- **States**: `queued → validating → transforming → loaded → verified`
- **Plugin checks to implement**: schema validation and referential integrity; declaring a gate body does not supply either implementation
- **Executor**: stdio adapter wrapping `dbt run` or `spark-submit`

## Pending worker decisions

Use `{{invoke "worker" "escalations"}}` to inspect pending escalations from
worker runs in the current project. The host reads the project's core inbox
locally or asks the selected daemon provider remotely. This read does not
resolve a decision or resume a run.

## Discovery

Use `weft docs list` to see all available documentation topics. Core platform topics:

- `platform-overview` — this document
- `custom-workflows` — YAML process definition schema
- `gate-authoring` — configuring quality gates
- `executor-adapters` — wrapping CLIs as executors

Installed plugins may contribute additional domain-specific topics.
