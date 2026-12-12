// Package opencode implements executor.Executor using the OpenCode CLI agent.
// OpenCode provides the agentic harness (file read/write, shell exec, git
// awareness, context management) backed by any model via its provider system.
// The model is selected via the executor's model config — users who don't
// care get OpenCode's default; users who do specify e.g. "opencode/kimi-k2.5".
package opencode

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// Config holds configuration for the OpenCode-based executor.
type Config struct {
	EnvAllowlist []string
	BinaryPath   string        // defaults to "opencode"
	Model        string        // model name for the API provider
	Timeout      time.Duration // execution timeout
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() Config {
	return Config{
		BinaryPath: "opencode",
	}
}

// Executor implements executor.Executor by wrapping the OpenCode CLI agent.
// OpenCode handles file editing, shell commands, git operations, and context
// management. It connects to the model via an OpenAI-compatible API configured
// through OpenCode's own config or environment variables.
type Executor struct {
	config Config
}

// Compile-time check.
var _ executor.Executor = (*Executor)(nil)

// NewAdapterFactory returns the in-process AdapterFactory:
// it creates OpenCode executors that build the shared structured prompt and
// stream it to `opencode run` via stdin with a bounded timeout. The daemon
// worker surface uses NewWorkerAdapterFactory (workeradapter.go) instead —
// see that constructor for the recipe differences.
//
// lookPath locates the opencode binary (nil means exec.LookPath); the factory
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

		// Verify the binary is available.
		path, err := lookPath(config.BinaryPath)
		if err != nil {
			return nil, fmt.Errorf("opencode CLI not found on PATH: %w (install from https://opencode.ai)", err)
		}
		config.BinaryPath = path

		return NewExecutor(config), nil
	}
}

// NewExecutor creates an Executor with the given config.
func NewExecutor(config Config) *Executor {
	if config.BinaryPath == "" {
		config.BinaryPath = "opencode"
	}
	return &Executor{config: config}
}

// ConfiguredModel reports the model this executor passes to the CLI.
// It exists so registry-parity tests can verify model overrides flow into
// created adapters without exporting the whole config.
func (e *Executor) ConfiguredModel() string { return e.config.Model }

// Execute generates a prompt from the quest, runs OpenCode in non-interactive
// mode, and returns events.
//
// Workspace precedence (highest first):
//  1. quest.Context.Extra["root"] — explicit per-request override.
//  2. workspace argument — the lease's workspace from the worker loop.
func (e *Executor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	workDir := workspace
	if root, ok := quest.Context.Extra["root"].(string); ok && root != "" {
		workDir = root
	}

	cli := &cliexec.CLIExecutor{AdapterKind: "opencode",
		EnvAllowlist: e.config.EnvAllowlist,
		Binary:       e.config.BinaryPath,
		Args:         buildArgs(e.config.Model),
		Stdin:        true,
		Prompt:       cliexec.BuildQuestPromptBody(quest),
		Timeout:      e.config.Timeout,
		// VerbosityDefault, not Verbose. This recipe is registered only for
		// builtins.SurfaceInProcess — the in-process adapter registry, where
		// os.Stdout IS the JSON-RPC transport, so teeing engine stdout there
		// interleaves raw engine text between protocol frames. Default routes
		// it to os.Stderr instead: the operator still sees the output and the
		// protocol stream stays well-formed. (Corrected 2026-09-21 alongside
		// the pi adapter, which had copied this line; the corruption was
		// measured on the real binary through pi's identical recipe.)
		Verbosity: coreexecutor.VerbosityDefault,
	}
	return cli.Execute(ctx, workDir, quest)
}

func buildArgs(model string) []string {
	args := []string{"run"}
	if model != "" {
		args = append(args, "-m", model)
	}
	return args
}
