# Daemon retry-classification protocol

> Deep-dive on the retry-classification slice. For the full `daemon` component
> protocol and cross-cutting invariants, start at
> [daemon-stdio-protocol.md](daemon-stdio-protocol.md).

The host daemon worker classifies gate violations into retry dispositions
(`AUTO_FIX` / `HUMAN_DECISION` / `ESCALATE`) and renders human-facing
escalation prompts. That policy is SDLC-shaped and therefore owned by the
active plugin. The host previously imported `plugins/weft-local/workflow`
in-process (`internal/cli/daemon_worker.go` called
`loop.SetRetryPolicyProvider(workflow.NewProvider())`); that policy now sits behind the
host↔plugin stdio protocol so `internal/cli` stays domain-neutral.

## Neutral host interface

The host worker installs a `core/worker.RetryPolicyProvider` on its
`WorkflowRunner` via `SetRetryPolicyProvider`. This interface is neutral
(`Partition` / `EscalationPrompt` / `ShouldEscalate` / `ClassifyForRetry`, all
over `core/gate.Violation` + an opaque `[]any` annotations slice). Workers on any
daemon provider retry through the same seam.

The host-side, protocol-backed implementation lives in
`internal/cli/daemon_worker_retry_policy_backend.go`
(`pluginRetryPolicyBackend`). It imports only `core/worker`, `core/gate`,
`internal/plugin`, and the stdlib — never `plugins/weft-local`. It routes over
the `daemon` component and is installed by `buildRetryPolicyProvider` in
`internal/cli/daemon_worker.go` whenever a daemon provider is active; otherwise
the permissive `core/worker.DefaultRetryPolicyProvider()` baseline is used.

## Protocol methods (component = `daemon`) — FROZEN

An installed SDLC plugin MUST implement
these two methods with identical JSON shapes so the host provider behaves
equivalently with any daemon provider.

### `daemon.retry_classify`

Request:

```json
{
  "gate_name": "design_review",
  "violations": [
    { "type": "arch", "description": "choose backend", "severity": "high" }
  ],
  "annotations": [ { "action_class": "HUMAN_DECISION", "question": "Which backend?", "options": ["A","B"] } ]
}
```

- `violations[]`: neutral `core/gate.Violation` (`type`/`description`/`severity`).
  `core/gate.Violation` is an alias for the canonical `core/result.Violation`,
  whose JSON tags ARE this wire shape — both sides of the protocol marshal the
  same declaration directly (no hand-rolled mirrors; enforced by the
  `NeutralViolation` contract in `tools/lint-wire-payload-shape`).
- `annotations[]`: per-violation opaque policy, aligned by index with
  `violations`. Each entry is raw JSON. A `null` entry means "no policy"; the
  plugin degrades it to the auto-fix (zero) policy. The host does NOT interpret
  these — it marshals verbatim whatever the gate attached to
  `gate.RunResult.Annotations`. The neutral carrier the plugin understands is a
  JSON object with keys `action_class`, `request_escalation`, `question`,
  `options` (see `plugins/weft-local/workflow.ViolationPolicy`, whose JSON tags
  match this carrier so it round-trips losslessly).

Response:

```json
{
  "labels": ["HUMAN_DECISION"],
  "should_escalate": true,
  "auto_fix_indices": [],
  "escalate_indices": [0]
}
```

- `labels[]`: parallel to `violations`; the disposition for each
  (`AUTO_FIX` | `HUMAN_DECISION` | `ESCALATE` | `""`). Neutral strings.
- `should_escalate`: true if any violation routes to human review.
- `auto_fix_indices` / `escalate_indices`: indices into the request's
  `violations` for the two `Partition` groups. The host rebuilds the
  partitioned violation + annotation subsets from these indices against its OWN
  in-memory slices, so it never has to reconstruct annotation content. Partition
  preserves within-group order, so the index lists are unambiguous.

A single `retry_classify` round-trip serves `ClassifyForRetry`,
`ShouldEscalate`, and `Partition` host-side.

### `daemon.retry_prompt`

Request: same as `retry_classify` plus a `fallback` string. Response:

```json
{ "question": "Which backend?", "options": ["A", "B"] }
```

Maps to `RetryPolicyProvider.EscalationPrompt`. An empty `question` lets the
host fall back to its built-in default.

## Providers that do not serve these methods

- **Methods:** `daemon.retry_classify`, `daemon.retry_prompt`.
- **weft-local:** implemented (`plugins/weft-local/pluginserver/bridge_daemon_retry.go`).
- **A daemon provider that does not serve them** returns `NOT_FOUND`, and the host
  provider degrades to the permissive default (all auto-fix, no escalation, empty
  prompt, so the caller falls back). That is functionally safe but loses
  human-in-the-loop routing until the provider serves the methods.
- **Wire contract source of truth:** the frozen shapes above plus the contract
  tests in `plugins/weft-local/pluginserver/bridge_daemon_retry_test.go`.

## Known seam (gate-annotation propagation)

In plugin-remote worker mode the annotations the host holds came from the gate
evaluation, which crosses the process boundary; `gate.RunResult.Annotations`
carries `json:"-"`, so those annotations currently arrive `nil` at the host.
The retry provider then yields zero-policy classification (everything
auto-fix) — the SAME behavior the in-process provider produces when annotations
are absent. T6 FREEZES the protocol shapes and provides the neutral provider so
that when full annotation round-trip over the gate protocol lands (separate
task), classification becomes meaningful with zero protocol change. The parity
test exercises the WITH-annotations path (in-process registry preserves them),
proving the protocol is correct when annotations ARE present.
