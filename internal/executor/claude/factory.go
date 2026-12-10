// This file owns both registry factory recipes for the claude engine, so the
// host registries (internal/app, internal/cli) construct claude adapters from
// one place instead of hand-rolling them (A5 registry unification).
//
// The two recipes are deliberately NOT merged:
//
//   - NewAdapterFactory (in-process adapter registry) creates a
//     ClaudeCodeExecutor: template-generated prompt (GeneratePrompt),
//     one-shot cliexec.Run with Config's bounded timeout, and ParseOutput's
//     multi-event splitting of claude's stdout (kept adapter-local by A4).
//   - NewWorkerAdapterFactory (daemon worker surface) creates a streaming
//     cliexec.CLIExecutor: the lease's marshalled Quest JSON on
//     stdin, `.mcp.json` tool-aware args when the project root has one,
//     verbosity-routed progress events.
//
// Converging them would change surface-visible behavior on one side or the
// other (prompt payload, event parsing, progress streaming), so the
// divergence is documented here instead.

package claude

import (
	"os"
	"path/filepath"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// NewAdapterFactory returns the in-process AdapterFactory.
// Claude is the required default engine: the factory performs no PATH lookup of
// its own (a missing binary surfaces as a FailedEvent at execution time),
// matching the historical fail-at-exec contract on both surfaces. When the
// registry injects a lookPath it is stored for the readiness probe, which then
// resolves the configured name at probe time instead of falling back to an
// independent PATH lookup.
func NewAdapterFactory(lookPath executor.LookPathFunc) executor.AdapterFactory {
	return func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		cliCfg := DefaultConfig()
		if cfg.BinaryPath != "" {
			cliCfg.BinaryPath = cfg.BinaryPath
		}
		cliCfg.Timeout = cfg.ExecutionTimeout
		cliCfg.EnvAllowlist = cfg.EnvAllowlist
		if cfg.Model != "" {
			cliCfg.Model = cfg.Model
		}
		// A configured binary_path is used as is. Otherwise keep the injected
		// lookPath for the probe: construction stays lookup-free so the catalog
		// contract holds, and the probe resolves at probe time.
		if cfg.BinaryPath == "" {
			cliCfg.probeLookPath = lookPath
		}
		return NewClaudeCodeExecutor(cliCfg), nil
	}
}

// NewWorkerAdapterFactory returns the daemon worker-surface AdapterFactory.
// projectRoot wires `.mcp.json` tool-aware mode (see WorkerArgs); verbosity
// routes the subprocess's stdout/stderr.
//
// Unlike the historical internal/cli construction, the factory honors
// cfg.Model: the per-lease model override flows into `claude --model`.
func NewWorkerAdapterFactory(projectRoot string, verbosity coreexecutor.Verbosity) executor.AdapterFactory {
	return func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		binary := cfg.BinaryPath
		if binary == "" {
			binary = "claude"
		}
		return &cliexec.CLIExecutor{AdapterKind: "claude",
			EnvAllowlist:    cfg.EnvAllowlist,
			Binary:          binary,
			Timeout:         cfg.ExecutionTimeout,
			Args:            WorkerArgs(projectRoot, cfg.Model),
			Stdin:           true,
			Verbosity:       verbosity,
			StdoutTransform: NewStreamJSONTextWriter,
		}, nil
	}
}

// WorkerArgs constructs the worker-surface claude argv:
//
//	--print --verbose --output-format stream-json --include-partial-messages [--model <model>] [--mcp-config <root>/.mcp.json --permission-mode bypassPermissions]
//
// If a .mcp.json file exists at the project root, tool-aware mode is enabled
// with --mcp-config and --permission-mode bypassPermissions flags. Otherwise
// it falls back to stateless --print mode. The prompt is sent via stdin,
// never argv.
func WorkerArgs(projectRoot, model string) []string {
	args := streamJSONArgs()
	if model != "" {
		args = append(args, "--model", model)
	}
	if projectRoot == "" {
		return args
	}
	mcpConfig := filepath.Join(projectRoot, ".mcp.json")
	if _, err := os.Stat(mcpConfig); err == nil {
		args = append(args, "--mcp-config", mcpConfig, "--permission-mode", "bypassPermissions")
	}
	return args
}
