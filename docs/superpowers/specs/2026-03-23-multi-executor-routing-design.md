# Multi-Executor Routing for Mode 1 Dispatch

## Problem

Weft has three executor backends (Claude, Codex, stdio) but only Claude is wired up. The orchestrating Claude session has no visibility into what executors are available or what they're good at. Users manually route to different models (e.g., using clink/codex for debugging) because the system can't express executor capabilities.

## Goals

1. **Capability matching** — route tasks to the model that excels at them
2. **Model diversity** — use different models to verify/collaborate, avoiding model bias
3. **Cost efficiency** — allocate tasks to executors that are cheap but sufficient

## Design Decision

The orchestrating LLM session is the router. It reads executor profiles (natural language + structured metadata), reasons about which executor fits the task, and dispatches explicitly. No algorithmic routing — the LLM is the algorithm.

## Components

### 1. ExecutorProfile type

New type in `internal/executor/profile.go`:

```go
type ExecutorProfile struct {
    Provider      string   `json:"provider"`       // "anthropic", "openai", "alibaba"
    CostTier      string   `json:"cost_tier"`      // "high", "medium", "low"
    ContextWindow int      `json:"context_window"`  // max tokens
    Strengths     []string `json:"strengths"`       // tags for quick filtering
    Description   string   `json:"description"`     // natural language for LLM orchestrator
}
```

Added as optional `Profile *ExecutorProfile` field on `ExecutorConfig`. Profiles are a routing concern set at registration time in `app.go`, not an execution concern owned by adapters. Adapter factories receive `ExecutorConfig` but are not expected to read the `Profile` field — the registry populates `ExecutorInfo.Profile` from `ExecutorConfig.Profile` at `List()` time.

Note: `ContextWindow` values are illustrative and should reflect the configured model's actual limit.

### 2. ExecutorInfo updated

`ExecutorInfo` gains a `Profile *ExecutorProfile` field so the registry can serve profiles through its `List()` method.

### 3. LoadFromConfigBestEffort

New method on `ExecutorRegistry`:

```go
func (r *ExecutorRegistry) LoadFromConfigBestEffort(configs []ExecutorConfig) []error
```

Tries each config. On failure (e.g., binary not on PATH), logs at Info and skips. Returns slice of errors for diagnostics. Existing `LoadFromConfig` unchanged (fails fast).

### 4. Daemon tool: `profiles` action

New action on the daemon MCP tool. Requires adding `"profiles"` to the action enum in `Definition()` (currently `"dispatch", "scale", "status", "costs"`).

- **`daemon action=profiles`** — returns full executor profiles with descriptions. Called when the orchestrator needs to make a routing decision.
- **`daemon action=status`** — unchanged, stays lean (name, available slots, cost_tier). Called frequently for availability checks. Separating profiles from status avoids consuming orchestrator context window on every availability check.

The `profiles` handler merges `ExecutorInfo` fields (name, availability) with `ExecutorProfile` fields into a composite response struct:

```go
type profileEntry struct {
    Name          string   `json:"name"`
    Available     bool     `json:"available"`
    Provider      string   `json:"provider"`
    CostTier      string   `json:"cost_tier"`
    ContextWindow int      `json:"context_window"`
    Strengths     []string `json:"strengths"`
    Description   string   `json:"description"`
}

type profilesResult struct {
    Executors []profileEntry `json:"executors"`
}
```

Example response:

```json
{
  "executors": [
    {
      "name": "claude",
      "available": true,
      "provider": "anthropic",
      "cost_tier": "high",
      "context_window": 200000,
      "strengths": ["implementation", "design", "broad-context", "refactoring"],
      "description": "Strong at implementation, design, and tasks requiring broad codebase understanding. Default choice for feature work and refactoring."
    },
    {
      "name": "codex",
      "available": true,
      "provider": "openai",
      "cost_tier": "medium",
      "context_window": 200000,
      "strengths": ["debugging", "exploration", "verification", "contained-tasks"],
      "description": "Excels at focused debugging and exploration. Approaches problems differently from Claude, valuable for breaking through when Claude has been iterating. Strong at independent verification to avoid model bias."
    }
  ]
}
```

### 5. Registration in app.go

Register Claude and Codex adapter factories with profiles. Requires new import: `"wefthq.dev/weft/internal/executor/codex"`.

Use `LoadFromConfig` for Claude (must succeed — it's running us) and `LoadFromConfigBestEffort` for optional executors (Codex, future stdio). This way a missing `codex` binary logs a message but doesn't block startup.

Default configs:
- **claude** — adapter: claude, max_concurrent: 1, cost_tier: high (loaded via `LoadFromConfig`)
- **codex** — adapter: codex, max_concurrent: 1, cost_tier: medium (loaded via `LoadFromConfigBestEffort`)

stdio/opencode not in defaults — added via user configuration when available.

## Testing

- **`LoadFromConfigBestEffort`** — unit test in `registry_test.go`: verify partial success (one valid factory, one failing factory), verify returned errors, verify successful configs are registered.
- **`profiles` action** — unit test in `daemon_test.go`: register executors with profiles, call `handleProfiles`, verify response shape includes merged info + profile fields.
- **Profile on ExecutorInfo** — extend existing `registry_test.go` tests to verify `List()` includes profiles from config.

## What changes

- `daemon` tool `Definition()` — add `"profiles"` to action enum

## What doesn't change

- `Executor` interface
- `AdapterFactory` signature
- `daemon action=dispatch` logic (already accepts `executor=<name>`)
- Claude and Codex executor implementations
- `daemon action=status` response shape

## Usage flow

1. Orchestrator calls `daemon action=profiles` to understand available executors
2. Orchestrator examines the task (debugging? implementation? verification?)
3. Orchestrator picks an executor based on profiles and the three goals
4. Orchestrator calls `daemon action=dispatch task_id=X executor=codex`

## Future extensions

- **stdio/opencode config** — user-defined executor configs loaded from `.weft/executors.yaml`
- **Cloud routing** — Mode 2/3 moves the routing decision to C2 scheduler
- **Usage history** — track which executor worked on a task for diversity routing
