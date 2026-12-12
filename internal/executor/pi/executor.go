// Package pi implements executor.Executor using the pi coding agent
// (@earendil-works/pi-coding-agent). pi provides the agentic harness — its
// built-in read/bash/edit/write tools, skills discovery, and session
// management — backed by any model its provider catalog resolves.
//
// Two facts about pi shape both recipes in this package, and both were
// measured against pi 0.87.0 rather than inferred from another engine:
//
//   - pi has NO workspace flag (no `--dir`/`--cwd` equivalent). The
//     workspace reaches pi as the subprocess cwd, which cliexec sets from
//     the per-call workspace argument. An adapter that forgot this would
//     silently run pi in the daemon's inherited cwd.
//   - `--model` takes a pattern that pi resolves through its own catalog
//     (`provider/id`, a bare name, or a `:<thinking>` suffix). Unlike
//     opencode, a bare name needs NO provider prefix — pi fuzzy-matches it.
//     Rewriting the model here would break the `:high` thinking shorthand.
//
// pi also has no MCP surface of its own (`docs/usage.md`: "It intentionally
// does not include built-in MCP..."), which is why internal/install's pi
// client is asset-only — see internal/install/pi.go.
package pi

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// Config holds configuration for the pi-based executor.
type Config struct {
	EnvAllowlist []string
	BinaryPath   string        // defaults to "pi"
	Model        string        // model pattern resolved by pi's own catalog
	Timeout      time.Duration // execution timeout
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() Config {
	return Config{
		BinaryPath: "pi",
	}
}

// Executor implements executor.Executor by wrapping the pi CLI agent in
// non-interactive JSON mode.
type Executor struct {
	config Config
}

// Compile-time check.
var _ executor.Executor = (*Executor)(nil)

// NewAdapterFactory returns the in-process (host single-shot dispatch) AdapterFactory:
// it creates pi executors that build the shared structured prompt and stream
// it to `pi --mode json` via stdin with a bounded timeout. In JSON mode pi reads
// piped stdin and merges it into the initial prompt, so no positional message
// is required. The daemon worker surface uses NewWorkerAdapterFactory
// (workeradapter.go) instead — see that constructor for the differences.
//
// lookPath locates the pi binary (nil means exec.LookPath); the factory
// validates the binary exists on PATH at creation time.
func NewAdapterFactory(lookPath executor.LookPathFunc) executor.AdapterFactory {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		config := DefaultConfig()
		if cfg.BinaryPath != "" {
			config.BinaryPath = cfg.BinaryPath
		}
		config.Timeout = cfg.ExecutionTimeout
		config.EnvAllowlist = cfg.EnvAllowlist
		if cfg.Model != "" {
			config.Model = cfg.Model
		}

		path, err := lookPath(config.BinaryPath)
		if err != nil {
			return nil, fmt.Errorf("pi CLI not found on PATH: %w (install from https://pi.dev)", err)
		}
		config.BinaryPath = path

		if cfg.Invocation != nil {
			return newSessionExecutor(cfg, path, false, false, coreexecutor.VerbosityDefault)
		}
		return NewExecutor(config), nil
	}
}

// NewExecutor creates an Executor with the given config.
func NewExecutor(config Config) *Executor {
	if config.BinaryPath == "" {
		config.BinaryPath = "pi"
	}
	return &Executor{config: config}
}

// ConfiguredModel reports the model this executor passes to the CLI.
// It exists so registry-parity tests can verify model overrides flow into
// created adapters without exporting the whole config.
func (e *Executor) ConfiguredModel() string { return e.config.Model }

// Execute generates a prompt from the quest, runs pi in non-interactive
// JSON mode, and returns events.
//
// Workspace precedence (highest first):
//  1. quest.Context.Extra["root"] — legacy direct-adapter override.
//     Managed dispatch removes this field before supplying its workspace.
//  2. workspace argument — the lease's workspace from the worker loop.
//
// The resolved workspace becomes the subprocess cwd; pi has no workspace
// flag, so cwd is the only channel.
func (e *Executor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	workDir := workspace
	if root, ok := quest.Context.Extra["root"].(string); ok && root != "" {
		workDir = root
	}

	cli := &cliexec.CLIExecutor{AdapterKind: "pi",
		EnvAllowlist: e.config.EnvAllowlist,
		Binary:       e.config.BinaryPath,
		Args:         buildArgs(e.config.Model),
		Stdin:        true,
		Prompt:       cliexec.BuildQuestPromptBody(quest),
		Timeout:      e.config.Timeout,
		// VerbosityDefault, not Verbose. This recipe is registered only for
		// builtins.SurfaceInProcess — the host single-shot dispatch surface, where
		// os.Stdout IS the JSON-RPC transport. Verbose tees engine stdout to
		// os.Stdout and interleaves raw engine text between protocol frames
		// (measured: a raw pi invocation's stdio stream whose
		// second line was the engine's answer, not a JSON-RPC message).
		// Default routes engine stdout to os.Stderr instead, so the operator
		// still sees it and the protocol stream stays well-formed.
		Verbosity: coreexecutor.VerbosityDefault,
	}
	configureJSON(ctx, cli)
	return cli.Execute(ctx, workDir, quest)
}

// buildArgs constructs the in-process pi args. The prompt travels on stdin,
// so no `--` separator is needed here (there is no trailing positional).
func buildArgs(model string) []string {
	args := []string{"--mode", "json"}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}
