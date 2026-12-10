// Package executor provides the engine abstraction and RunnerRuntime.
// EngineDriver wraps specific AI tools (Claude, Codex, Gemini).
// RunnerRuntime manages the execution lifecycle (provision, execute, gate, cleanup).
// Context hydration uses generic map[string]any — no domain types.
package executor
