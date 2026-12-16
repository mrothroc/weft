# Transition Gate Runner

Synchronous, domain-free gate hook that fires on every deliberate state flip. Lives in [`core/transition/runner.go`](../core/transition/runner.go).

## What it is

`transition.Run(ctx, def, from, to, evidence, gates)` walks `def.GateBindings`, looks up each bound gate name in the supplied `gates` map, runs them in YAML order against the supplied `core/gate.StageOutput` evidence, and aggregates per-gate outcomes into a single `Result{Passed, Violations}`. Unbound transitions return `Passed=true` with no violations. Missing gates return `ErrGateNotFound` — misconfigured bindings never silently succeed here. Since release AE the same misconfiguration is also caught at **authoring time**: `weft workflow show` validates every binding against the active plugins' static gate declarations, so an author learns about an unresolvable name before any transition runs. See [architecture/gate-authoring-surfaces.md](architecture/gate-authoring-surfaces.md) for the authoring-time check, `allow_unresolved`, and the worker `on_unavailable` policy: `allow_if_unresolved` passes only inventory-absent names and escalates declared evaluator failures; legacy pass/fail/escalate are reason-agnostic, with escalate the default. This does not change synchronous `transition.Run` behavior.

An evaluator error remains a refusal: `transition.Run` wraps with `%w`, preserving
`*gate.EvaluationError` for `errors.As`, and returns no accepted result. It writes
no gate-evaluation or escalation row. `weft gate run` likewise refuses without a
lease and supplies provider-activation/dispatch guidance for missing providers.
The bundled release/design transition gates are deterministic; typed evaluator
failure is tested at the runner seam, not claimed as a reachable CLI fixture.
See [ADR 0012](adr/0012-runner-runtime-unavailable-policy.md).

The runner is deliberately small:

- Callers load `*process.ProcessDefinition` themselves and may cache it.
- Callers pass gates as `map[string]GateFunc`. The runner does not reach into a gate registry.
- The API is entity-agnostic — transitions are just `(from, to)` strings. The runner does not know about tasks, releases, designs, or any specific domain.

## Why it exists

Before `core/transition`, the agent-driven workflow runner was the only path that evaluated YAML-bound gates. Operator-driven transitions (`releases action=update`, `tasks action=update`) bypassed it. Handler-level gate patches kept missing handlers — the v1.12 deploy-gate failure mode shipped because the release transition had no single chokepoint.

`transition.Run` is the missing chokepoint. Handlers and agent-driven runners that flip state ask the same question through the same API.

## Release lifecycle model

Release status is deliberate workflow state. It is advanced by an operator, or by an agent-driven runner where the active YAML binding allows that execution path. Task activity does not derive and store a new release status.

The release lifecycle is:

1. `planned`
2. Operator triggers `planned -> in_progress`; `plan_review` runs.
3. `in_progress`
4. Operator triggers `in_progress -> deployed`; `release_shipped` runs.
5. `deployed`

"Release activity" is a query over related tasks, status logs, and work evidence. It is not a separate stored state and it does not auto-advance the release. The only intentional cross-entity coupling is read-only: the task implementation handoff precondition may ask whether its release is `in_progress` before allowing `ready_for_implementation -> claimed`.


## Callers

| Caller | Location | Role |
|--------|----------|------|
| Release update handler | weft-local plugin (`releases action=update`) | Operator-driven status flips |
| Design update handler | weft-local plugin (`designs action=update`) | Routes design status through `transition.Run` |
| Escalation resolver | weft-local plugin (`resolve_escalation`) | Routes escalation resolution through `transition.Run` |
| Agent-driven workflow runner | `core/worker` | Multi-stage workflow execution |

## target-repo / cwd-aware gate convention

In weft OSS, the bundled `weft-local` storage plugin resolves the target using
[`plugins/weft-local/internal/gates/targetrepo.go`](../plugins/weft-local/internal/gates/targetrepo.go).
Set `repo:<name>` on the release to the basename of the checkout you will deploy
from. Only a nonblank `repo:` label names the target. A `scope:` label names a
work area, such as `scope:runtime`, and is never read as a repository, even
when its value equals the checkout's name. A release with no usable `repo:`
label is refused with the remedy to add `repo:<name>`. The same rule and remedy
apply to the deploy gate, release code-review start and review evidence
publication.

A separate storage plugin applies historical aliases when matching the selected
target to a checkout basename. Its resolver is `internal/releasegate/targetrepo.go`
in that plugin's own repository.

## Deploy gate: where it runs, and how to trigger it

In `weft-local`, flipping a release from `in_progress` to `deployed` runs the
`release_shipped` gate. The gate requires exactly one resolved target worktree,
including for documentation-only releases. Missing or mismatched worktree
evidence blocks the transition. The gate also checks the following conditions.

1. **All tasks completed — except `cancelled`, which is excluded from the basis.** Any task still `todo`, `claimed`, `in_progress`, `blocked` or `needs_design` is a critical violation; a cancelled task neither blocks nor counts, so never delete or relocate one "to clear the gate" (see [release-deploy-ceremony.md](../sdlc-contract/docs/release-deploy-ceremony.md)).
2. **The target worktree is clean.** Uncommitted files are a critical violation.
3. **The target branch is pushed.** A branch with no upstream, unpushed commits, or divergence from upstream is a critical/high violation depending on shape.

**The gate runs inside the locally-installed plugin process** and reads the operator's process cwd for worktree evidence — it is not evaluated server-side. Two consequences:

- **Deploy via the CLI from the target checkout.** Run `weft releases update --release-id <id> --status deployed` inside that checkout. MCP supplies the daemon's working directory. If target resolution fails, the gate reports the reason and identifies the checkout it needs.
- **A change to the gate's own logic requires reinstalling the plugin** to take effect locally — the running gate is the installed plugin binary. Merging the source change alone does not update the local gate until the plugin is reinstalled.

**Operator workflow:**

1. **Verify completion.** Confirm all release tasks are completed (`releases action=get release_id=<id>`).
2. **Confirm worktree state** in the target-repo checkout: `git status` reports nothing uncommitted and `git rev-list @{u}..HEAD` is empty (branch pushed).
   Run the [release review](architecture/code-review-invocation.md) over the complete
   file set with `--base-ref` set to the commit before the first release PR.
   Without `weft-review.yaml`, a complete static pass satisfies weft-local’s review
   check. A committed policy can require `attest` or a command reviewer in addition.
   Complete a pending attestation with `weft code attest`. The gate checks the latest
   attempt per reviewer. Even optional reviewers can block deployment with HIGH
   or CRITICAL findings. Only eligible HIGH findings allow audited deferral.
3. **Trigger the transition from the checkout.** From the target-repo root, run `weft releases update --release-id <id> --status deployed`. The handler routes through [`transition.Run`](../core/transition/runner.go), which calls the `release_shipped` gate.
4. **If the gate rejects,** the violation names the unmet condition (incomplete tasks, dirty worktree, unpushed branch, detached HEAD, unresolved target repo, or missing, incomplete or mismatched review evidence). On weft-local, `release_review_required` means historical V1 evidence needs a fresh release review. Fix the underlying state and retry — the gate is the single chokepoint, so retrying after a fix is cheap. Never `force=true` to bypass a true-positive.

**On `force=true`:** it skips the structural gate. Its only legitimate use is to revert a release from `deployed` back to `in_progress` when a deploy failed and its tasks must be reopened. It is not an "I know better" escape hatch — bypassing the gate to ship reintroduces the unverified-deploy-state failure mode the gate exists to prevent. The release-scoped **code-review requirement** is not skippable by a bare `force=true` at all; the normal path is a release-scoped review, and its only bypass is the audited `--allow-skip-code-review` emergency hatch described in [release-deploy-ceremony.md](../sdlc-contract/docs/release-deploy-ceremony.md).

## Single-shape gate system

`transition.Run`, the agent-driven workflow runner, and the MCP gate handler all consume `core/gate` interfaces (`GateFunc`, `StageOutput`, `Violation`) — a typed, domain-free contract. The MCP-side wiring lives in [`internal/process/registry.go`](../internal/process/registry.go) (`GateRegistry`), which returns `core/gate.Result` directly.

There is no top-level `internal/gate.Pipeline[T]` shape: plugin-shaped review primitives live entirely in each plugin. `weft-local` owns its review package at [`plugins/weft-local/review`](../plugins/weft-local/review/) (imported by consumers as `pluginreview`); another installed plugin owns its own equivalent. See [architecture.md](architecture.md#gate-system) and the gate implementations under [`plugins/weft-local/internal/gates/`](../plugins/weft-local/internal/gates/).

Don't reintroduce a top-level `internal/gate` package; if a primitive needs to be shared across plugins, lift it to `core/gate` (typed, domain-free) instead. The structural enforcement is `make lint-core-purity`, which covers `internal/plugin/` and `internal/process/`.
