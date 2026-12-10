# Tool-Aware Executor Mode for Remote Workers

## Problem

Remote workers currently execute tasks via stateless subprocess calls (`claude --print` and `codex exec ... -`). This mode has no MCP tool bridge, so tasks that rely on weft tools (`tasks`, `designs`, `code`, `clink`) cannot execute reliably.

Current behavior in code:

- `internal/cli/daemon.go` `buildEngineFactory()` shells out directly:
  - Claude: `claude --print`
  - Codex: `codex exec -s workspace-write -`
- `internal/executor/claude/prompt.tmpl` instructs the model to use MCP tools, but the current worker invocation does not attach MCP servers.

## Goals

1. Enable remote executors to call project MCP tools in non-interactive runs.
2. Preserve deterministic machine-readable completion/failure behavior.
3. Keep remote execution security-bounded to worker/project scope.
4. Maintain a safe fallback path when tool-aware mode is unavailable.

## Non-Goals

1. Replacing the whole worker runtime with an in-process agent loop.
2. Introducing interactive TTY sessions for worker execution.
3. Expanding tool permissions beyond current project/workspace boundaries.

## Option Analysis

### Option A: Claude CLI with MCP config (`claude --print --mcp-config ...`)

Use Claude non-interactive mode and pass project MCP config explicitly.

Example shape:

```bash
claude --print \
  --output-format json \
  --mcp-config /path/to/project/.mcp.json \
  --strict-mcp-config \
  --permission-mode bypassPermissions \
  --model <model>
```

#### 1. CLI support

Supported by the currently installed CLI:

- `--print` (non-interactive)
- `--mcp-config`
- `--strict-mcp-config`
- `--output-format` (`text|json|stream-json`)
- `--permission-mode`

Important correction: the CLI command is `claude --print ...`, not `claude code --print`.

#### 2. MCP configuration

MCP servers come from `.mcp.json` (or explicit JSON string) passed via `--mcp-config`.
Using `--strict-mcp-config` constrains tool exposure to only the provided config (prevents accidental user/global MCP server injection).

Recommended source of truth:

- Primary: `<project-root>/.mcp.json`
- Optional override from daemon executor config (future)

#### 3. Security model

Subprocess permissions are the worker process permissions. Claude can only invoke tools/commands available in that environment.

Controls to apply:

- Run worker in isolated environment/container with least privileges.
- Use `--strict-mcp-config` to lock allowed MCP servers.
- Keep `cmd.Dir` at project root and avoid broad writable mounts.
- Only use `--permission-mode bypassPermissions` in non-interactive worker sandboxes where human approval is impossible.

#### 4. Output capture

Two viable patterns:

- `--output-format text` and keep current heuristic parser (least change, brittle).
- `--output-format json` and parse deterministic assistant output/event payload (recommended).

For robust worker protocol bridging, prefer JSON output and convert to `AdapterEvent` terminal event plus evidence.

#### Assessment

Best near-term path. Minimal architecture change, real tool access, explicit configuration boundary.

---

### Option B: Non-interactive Claude with tool definitions in system prompt

Inject tool names/specs directly into prompt, but do not attach MCP servers.

#### 1. CLI support

Technically possible via `--system-prompt` or prompt template changes.

#### 2. MCP configuration

None. Prompt text does not register executable tools.

#### 3. Security model

No additional tool attack surface because tools are not actually available. But this fails functional goal.

#### 4. Output capture

Same as current `--print` behavior.

#### Assessment

Not sufficient. This reproduces current failure mode where the model is told tools exist but cannot call them.

---

### Option C: Execute `weft` itself as the worker subprocess

Have worker invoke `weft` CLI as the executor process so MCP registrations are "in-process" with weft.

#### 1. CLI support

`weft` can run commands/tools, but it is not a drop-in LLM executor process for task completion by itself.

#### 2. MCP configuration

`weft` hosts tools/services, but MCP still needs an LLM client capable of function/tool calling. Running only `weft` does not replace Claude/Codex reasoning/execution.

#### 3. Security model

Potentially larger blast radius because a weft subprocess can access all local capabilities configured for that runtime.

#### 4. Output capture

Output capture is possible, but you now need a second orchestration layer to pair weft tool runtime + model runtime.

#### Assessment

High complexity for little gain in this phase. Better treated as a future "local tool bridge daemon" concept, not the immediate fix.

---

### Option D (Recommended): Tool-aware profile with dual-mode executor strategy

Adopt Option A for Claude, but formalize it as a first-class executor mode with compatibility fallback.

Behavior:

1. If tool-aware mode is enabled and MCP config exists, run Claude with `--mcp-config` + `--strict-mcp-config`.
2. If unavailable, fall back to stateless `--print` and mark evidence as degraded capability.
3. Keep Codex path unchanged initially unless/until Codex tool-bridge requirements are defined.

#### Why this is better than pure A

Pure A assumes all workers always have valid MCP config and compatible CLI. D adds rollout-safe fallback and explicit mode handling for mixed fleets.

## Recommended Design

### 1. Add executor capability mode in daemon config

Extend `ExecutorDefinition` with explicit execution mode fields (example names):

- `tool_aware: bool` (default `false`)
- `mcp_config_path: string` (default `.mcp.json` relative to project root)
- `strict_mcp_config: bool` (default `true`)
- `output_format: string` (`json` recommended)

This keeps behavior opt-in and backwards compatible.

### 2. Update `buildEngineFactory()` command construction

For Claude adapter:

- Current: `claude --print`
- Tool-aware: `claude --print --mcp-config <resolved-path> --strict-mcp-config --output-format json ...`

Use the existing per-task root (`quest.Context.Extra["root"]`) / worker project root to resolve MCP config path.

### 3. Deterministic response contract

Move tool-aware executor path to structured output consumption:

- Prefer JSON output from Claude CLI.
- Extract terminal state and human-readable summary/evidence from structured payload.
- Preserve stderr in evidence for debugging.

If JSON parse fails, emit failed event with parse diagnostics and raw output evidence.

### 4. Security controls

Operational requirements:

- Workers run in sandboxed runtime (container/VM) with least privilege.
- Project workspace is the only writable code mount.
- `.mcp.json` is project-controlled and reviewed.
- `--strict-mcp-config` enabled by default.

Policy note:

- `--permission-mode bypassPermissions` is acceptable only for non-interactive remote workers where permission prompts cannot be answered and runtime isolation already enforces boundaries.

### 5. Fallback and observability

If tool-aware launch preconditions fail (missing `.mcp.json`, unsupported CLI flag, command error):

- Log structured warning with reason + engine name.
- Fallback to stateless run only if configured `allow_tool_aware_fallback=true`.
- Include execution-mode tag in evidence/logs: `tool_aware` or `stateless_fallback`.

## Security Model Summary

1. Trust boundary remains the worker host/container.
2. MCP config defines allowed tool servers.
3. Strict config flag prevents tool-scope drift from user/global configuration.
4. Least privilege at OS/container layer remains mandatory because tool-aware mode intentionally enables higher capability inside that boundary.

## Output Capture Summary

1. Continue subprocess stdout/stderr capture.
2. Prefer machine-readable (`--output-format json`) for robust terminal-state extraction.
3. Store parsed summary + raw output as command evidence for auditability.

## Rollout Plan

1. Phase 1: Add config fields and command wiring for Claude tool-aware mode (opt-in).
2. Phase 2: Add JSON-output parser path and fallback guardrails.
3. Phase 3: Add integration tests for:
   - tool-aware success with mock MCP server
   - missing/invalid `.mcp.json`
   - strict config enforcement
   - fallback behavior
4. Phase 4: Enable by default for remote workers once fleet validation is complete.

## Decision

Choose **Option D** (tool-aware profile built on Option A).

- Option A supplies the correct primitive (real MCP tools in non-interactive CLI).
- Option D adds required production concerns: compatibility fallback, explicit config, deterministic parsing, and security defaults.
- Option B does not provide actual tool execution.
- Option C is an architectural detour for this problem.
