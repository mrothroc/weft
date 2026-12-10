// This file is the daemon worker-surface pi adapter. It mirrors the
// structure established by opencode/workeradapter.go during the A5 registry
// unification: every pi construction recipe lives in this package, and the
// host registries (internal/app, internal/cli) never hand-roll adapters.
//
// Construction order of pi args (matches the regression tests):
//
//	pi --mode json [--approve] [--model <pattern>] -- <prompt>
//
// The trailing `--` is load-bearing, not decoration. cliexec appends the
// prompt as the final positional argument, and a task description that
// begins with `-` would otherwise be parsed as a pi flag. pi documents
// `pi -p -- "- Summarize these points"` as the supported escape, and the
// separator is harmless for every prompt that does not need it.
//
// Workspace flows in per-call via the iexecutor.Executor.Execute(ctx,
// workspace, quest) parameter, NOT via mutable adapter state, so a single
// WorkerAdapter instance is safe to share across leases. pi has no
// workspace flag; the workspace reaches it as the subprocess cwd.
//
// Deliberate divergences from the in-process Executor recipe (executor.go),
// matching the adjudication already recorded for opencode:
//
//   - prompt transport: the worker passes the prompt as a trailing
//     positional argument (cliexec Stdin=false, defaulting to
//     Task.Description); the in-process recipe streams the structured
//     cliexec.BuildQuestPrompt via stdin. Both shapes are characterization-
//     locked on their surfaces.
//
// One divergence from opencode is pi-specific and deliberate: pi's model
// argument is passed VERBATIM. opencode prefixes bare names with
// `opencode/` because its catalog rejects them; pi fuzzy-matches bare
// patterns and gives `:<thinking>` meaning, so rewriting would break it.

package pi

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// WorkerConfig configures a WorkerAdapter.
type WorkerConfig struct {
	EnvAllowlist []string
	// Binary is the absolute path to the pi binary. Required.
	Binary string

	// Model is the value passed via `--model` to pi. Empty means "let pi
	// pick its configured default" — no `--model` flag is emitted.
	Model string

	// SkipPermissions inserts `--approve` after `--mode json` when true. pi has
	// no tool-permission prompt to skip (it ships none by design); its
	// nearest analog is trusting project-local files — skills, extensions
	// and `.pi/settings.json` — for the run. That is opt-in for local
	// workers and safe for containerized cloud workers, the same posture
	// the flag carries for opencode.
	SkipPermissions bool

	// Timeout bounds pi wall-clock duration. Zero means no extra timeout
	// beyond the parent context.
	Timeout time.Duration

	// Verbosity controls how pi's stdout/stderr surface to the operator's
	// terminal.
	Verbosity coreexecutor.Verbosity
}

// WorkerAdapter is the pi-aware worker-surface iexecutor.Executor. Its
// Execute method builds pi args from the config plus the per-call
// workspace, then delegates to a cliexec.CLIExecutor.
type WorkerAdapter struct {
	cfg WorkerConfig
}

// NewWorkerAdapter constructs a WorkerAdapter. The binary path must be
// non-empty; callers should pre-validate it via exec.LookPath before
// instantiating the adapter (NewWorkerAdapterFactory does).
func NewWorkerAdapter(cfg WorkerConfig) *WorkerAdapter {
	return &WorkerAdapter{cfg: cfg}
}

// Compile-time interface check.
var _ iexecutor.Executor = (*WorkerAdapter)(nil)

// ConfiguredModel reports the model this adapter passes to pi. It exists so
// registry-parity tests can verify model overrides flow into created
// adapters without exporting the whole config.
func (a *WorkerAdapter) ConfiguredModel() string { return a.cfg.Model }

// NewWorkerAdapterFactory returns the daemon worker-surface AdapterFactory.
// It validates pi is on PATH at creation time and constructs a WorkerAdapter
// using the resolved execution timeout. lookPath locates the pi binary
// (nil means exec.LookPath).
func NewWorkerAdapterFactory(skipPermissions bool, verbosity coreexecutor.Verbosity, lookPath iexecutor.LookPathFunc) iexecutor.AdapterFactory {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		binary := cfg.BinaryPath
		if binary == "" {
			binary = "pi"
		}
		path, err := lookPath(binary)
		if err != nil {
			return nil, fmt.Errorf("pi not found on PATH: %w", err)
		}
		if cfg.Invocation != nil {
			return newSessionExecutor(cfg, path, true, skipPermissions, verbosity)
		}
		return NewWorkerAdapter(WorkerConfig{
			Binary:          path,
			Model:           cfg.Model,
			SkipPermissions: skipPermissions,
			Timeout:         cfg.ExecutionTimeout,
			EnvAllowlist:    cfg.EnvAllowlist,
			Verbosity:       verbosity,
		}), nil
	}
}

// Execute builds the pi-specific args and runs pi via the generic cliexec
// primitive. The workspace argument is what puts pi in the lease's worktree:
// pi has no workspace flag, so cliexec's cwd is the only channel. When
// workspace is empty pi inherits the caller's cwd for direct adapter callers.
// Managed dispatch always supplies the provisioned per-lease workspace.
func (a *WorkerAdapter) Execute(ctx context.Context, workspace string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	exec := &cliexec.CLIExecutor{AdapterKind: "pi",
		EnvAllowlist: a.cfg.EnvAllowlist,
		Binary:       a.cfg.Binary,
		Args:         buildWorkerArgs(a.cfg.Model, a.cfg.SkipPermissions),
		Stdin:        false, // pi takes the prompt as a trailing positional arg
		Timeout:      a.cfg.Timeout,
		Verbosity:    a.cfg.Verbosity,
	}
	configureJSON(ctx, exec)
	return exec.Execute(ctx, workspace, quest)
}

// buildWorkerArgs constructs the pi CLI args (without the trailing prompt —
// cliexec appends that) in the canonical order:
//
//	--mode json [--approve] [--model <pattern>] --
//
// The model is passed verbatim: pi resolves `provider/id`, bare names and
// `:<thinking>` suffixes through its own catalog.
func buildWorkerArgs(model string, skipPermissions bool) []string {
	args := make([]string, 0, 6)
	args = append(args, "--mode", "json")
	if skipPermissions {
		args = append(args, "--approve")
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	// Must stay last: cliexec appends the prompt directly after these args,
	// and a prompt beginning with `-` would otherwise be parsed as a flag.
	return append(args, "--")
}
