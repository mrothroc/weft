// Package builtins registers the built-in engine adapter factories (claude,
// codex, opencode, pi) on an executor registry. It is the single registration
// authority for both host execution surfaces:
//
//   - internal/app (the in-process adapter registry), and
//   - internal/cli (the daemon worker/scheduler surface).
//
// Both call Register with their surface's Options, so adapter resolution —
// which engine names exist, how binaries are PATH-gated, and how config
// models flow into the created adapters — is identical by construction.
// Before A5 each call site hand-rolled its own factories and they drifted
// (e.g. the worker construction silently dropped cfg.Model for claude and
// codex).
//
// The per-engine execution recipes intentionally differ between the two
// surfaces; the recipes and the rationale live in the adapter packages
// themselves (claude/factory.go, codex NewWorkerAdapterFactory,
// opencode/workeradapter.go). Summary of the A5 cross-adapter adjudication:
//
//   - prompt building: the codex/opencode structured prompt is shared
//     (cliexec.BuildQuestPrompt); claude keeps its template prompt
//     adapter-local by design (A4).
//   - ErrWaitDelay: codex's in-process recipe maps exit-0-with-leaked-
//     grandchild to FailedEvent; the cliexec streaming recipe maps it to
//     CompleteEvent. Kept divergent, documented in codex.eventFromResult.
//   - timeout terminal event: codex's in-process recipe emits an explicit
//     FailedEvent("timed out"); cliexec closes the stream without a
//     terminal event and consumers treat the missing completion as
//     failure. Kept divergent, documented in cliexec.emitTerminal and
//     codex.eventFromResult — converging would change daemon-visible
//     failure reasons and retry classification.
package builtins

import (
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/opencode"
	"wefthq.dev/weft/internal/executor/pi"
)

// Surface selects which execution surface's adapter recipes Register wires.
type Surface int

const (
	// SurfaceInProcess is the in-process adapter registry (internal/app):
	// structured prompts, bounded timeouts, one-shot terminal events.
	SurfaceInProcess Surface = iota

	// SurfaceWorker is the daemon worker/scheduler surface (internal/cli):
	// streaming cliexec adapters, verbosity routing, lease task-spec
	// stdin. All surfaces consume the resolved execution timeout.
	SurfaceWorker
)

// Options carries the per-surface knobs for the built-in adapter factories.
type Options struct {
	// Surface selects the per-engine execution recipe set.
	Surface Surface

	// ProjectRoot wires claude's `.mcp.json` tool-aware mode on the worker
	// surface. Ignored in-process.
	ProjectRoot string

	// Verbosity routes engine stdout/stderr on the worker surface, and the
	// in-process opencode/pi adapter output. Claude/codex in-process recipes
	// tee output directly and ignore it.
	Verbosity coreexecutor.Verbosity

	// SkipPermissions inserts opencode's --dangerously-skip-permissions and
	// pi's --approve on the worker surface. Ignored in-process. The two
	// flags are not the same mechanism — pi ships no permission prompt, so
	// its nearest analog is trusting project-local files; see
	// pi.WorkerConfig.SkipPermissions.
	SkipPermissions bool

	// LookPath gates codex, opencode and pi on binary availability at factory
	// time (claude never probes PATH — it is the required default engine
	// and fails at exec time). Nil means exec.LookPath; tests inject stubs.
	LookPath executor.LookPathFunc
}

// DefaultRequiredExecutorConfigs returns the built-in executors that the app
// loads on the required path.
func DefaultRequiredExecutorConfigs() []executor.ExecutorConfig {
	return []executor.ExecutorConfig{
		{
			Name: "claude", Adapter: "claude", MaxConcurrent: 1,
			Profile: &executor.ExecutorProfile{
				Provider:      "anthropic",
				CostTier:      "high",
				ContextWindow: 200000,
				Strengths:     []string{"implementation", "design", "broad-context", "refactoring"},
				Description:   "Strong at implementation, design, and tasks requiring broad codebase understanding. Default choice for feature work and refactoring.",
			},
		},
	}
}

// DefaultOptionalExecutorConfigs returns built-in executors loaded best-effort
// because their binaries may not be present on every operator machine.
func DefaultOptionalExecutorConfigs() []executor.ExecutorConfig {
	return []executor.ExecutorConfig{
		{
			Name: "codex", Adapter: "codex", MaxConcurrent: 1,
			Profile: &executor.ExecutorProfile{
				Provider:      "openai",
				CostTier:      "medium",
				ContextWindow: 200000,
				Strengths:     []string{"debugging", "exploration", "verification", "contained-tasks"},
				Description:   "Excels at focused debugging and exploration. Approaches problems differently from Claude, valuable for breaking through when Claude has been iterating. Strong at independent verification to avoid model bias.",
			},
		},
		{
			Name: "opencode", Adapter: "opencode", MaxConcurrent: 1,
			Profile: &executor.ExecutorProfile{
				Provider:      "alibaba",
				CostTier:      "low",
				ContextWindow: 128000,
				Strengths:     []string{"cost-efficiency", "implementation", "contained-tasks"},
				Description:   "OpenAI-compatible API executor for Qwen models. Useful as a low-cost implementation and task execution option.",
			},
		},
		{
			Name: "pi", Adapter: "pi", MaxConcurrent: 1,
			Profile: &executor.ExecutorProfile{
				// Provider is "multi" rather than a named vendor because pi
				// resolves models through its own multi-provider catalog and
				// the default is per-operator configuration, not a property
				// of the engine. Naming one vendor here would be a fact this
				// struct cannot keep true.
				Provider:      "multi",
				CostTier:      "medium",
				ContextWindow: 200000,
				Strengths:     []string{"implementation", "contained-tasks", "model-portability"},
				Description:   "Lightweight agentic CLI harness (read/bash/edit/write plus Agent Skills) that runs against any model in its multi-provider catalog. Useful when the task should be pinned to a specific model or thinking level rather than an engine's built-in default.",
			},
		},
	}
}

// DefaultExecutorConfigs returns the full intended built-in executor set.
func DefaultExecutorConfigs() []executor.ExecutorConfig {
	required := DefaultRequiredExecutorConfigs()
	optional := DefaultOptionalExecutorConfigs()
	out := make([]executor.ExecutorConfig, 0, len(required)+len(optional))
	out = append(out, required...)
	out = append(out, optional...)
	return out
}

// DefaultEngineNames returns the names from DefaultExecutorConfigs in load
// order. This is an identity list, not a PATH availability probe.
func DefaultEngineNames() []string {
	configs := DefaultExecutorConfigs()
	names := make([]string, 0, len(configs))
	for _, cfg := range configs {
		names = append(names, cfg.Name)
	}
	return names
}

// Register registers the claude, codex, opencode and pi adapter factories on r.
// Engine names and PATH-gating semantics are identical for both surfaces;
// only the execution recipes behind the factories differ (see Options and
// the package doc).
func Register(r *executor.ExecutorRegistry, opts Options) {
	switch opts.Surface {
	case SurfaceWorker:
		r.RegisterAdapter("claude", claude.NewWorkerAdapterFactory(opts.ProjectRoot, opts.Verbosity))
		r.RegisterAdapter("codex", codex.NewWorkerAdapterFactory(opts.Verbosity, opts.LookPath))
		r.RegisterAdapter("opencode", opencode.NewWorkerAdapterFactory(opts.SkipPermissions, opts.Verbosity, opts.LookPath))
		r.RegisterAdapter("pi", pi.NewWorkerAdapterFactory(opts.SkipPermissions, opts.Verbosity, opts.LookPath))
	default:
		r.RegisterAdapter("claude", claude.NewAdapterFactory(opts.LookPath))
		r.RegisterAdapter("codex", codex.NewAdapterFactory(opts.LookPath))
		r.RegisterAdapter("opencode", opencode.NewAdapterFactory(opts.LookPath))
		r.RegisterAdapter("pi", pi.NewAdapterFactory(opts.LookPath))
	}
}
