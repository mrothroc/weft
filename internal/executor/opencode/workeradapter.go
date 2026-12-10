// This file is the daemon worker-surface opencode adapter. It was merged in
// from internal/cli/opencodeadapter as part of the A5 registry unification so
// that every opencode construction recipe lives in this package — the host
// registries (internal/app, internal/cli) no longer hand-roll adapters.
//
// The worker recipe builds opencode-specific CLI arguments — the
// `--dir <workspace>` flag, the `opencode/` provider prefix on bare model
// names, and the `--dangerously-skip-permissions` flag — then delegates the
// subprocess launch + event emission to the generic cliexec primitive.
//
// Construction order of opencode args (matches the regression tests):
//
//	opencode run [--dangerously-skip-permissions] [--dir <ws>] [-m <model>] -- <prompt>
//
// Workspace flows in per-call via the iexecutor.Executor.Execute(ctx,
// workspace, quest) parameter, NOT via mutable adapter state. Consequently a
// single WorkerAdapter instance is safe to share across leases.
//
// Deliberate divergences from the in-process Executor recipe (executor.go),
// kept and documented as part of the A5 adjudication:
//
//   - prompt transport: the worker passes the prompt as a trailing positional
//     argument (cliexec Stdin=false, defaulting to Task.Description); the
//     in-process recipe streams the structured cliexec.BuildQuestPrompt via
//     stdin. Both shapes are characterization-locked on their surfaces.
//   - args: the worker emits `--dir` and the `opencode/` provider prefix
//     (regression-tested fixes); the in-process recipe passes the model
//     verbatim and relies on cwd alone.

package opencode

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// WorkerConfig configures a WorkerAdapter.
type WorkerConfig struct {
	EnvAllowlist []string
	// Binary is the absolute path to the opencode binary. Required.
	Binary string

	// Model is the value passed via `-m` to opencode. Empty means "let
	// opencode pick its default" — no `-m` flag is emitted.
	Model string

	// SkipPermissions inserts `--dangerously-skip-permissions` after the
	// `run` subcommand when true. This is opt-in for local workers; safe
	// by default for cloud sandbox workers.
	SkipPermissions bool

	// Timeout bounds opencode wall-clock duration. Zero means no extra
	// timeout beyond the parent context.
	Timeout time.Duration

	// Verbosity controls how opencode's stdout/stderr surface to the
	// operator's terminal.
	Verbosity coreexecutor.Verbosity
}

// WorkerAdapter is the opencode-aware worker-surface iexecutor.Executor. Its
// Execute method builds opencode args from the config + the per-call
// workspace + the quest's prompt, then delegates to a cliexec.CLIExecutor.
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

// ConfiguredModel reports the model this adapter passes to opencode.
// It exists so registry-parity tests can verify model overrides flow into
// created adapters without exporting the whole config.
func (a *WorkerAdapter) ConfiguredModel() string { return a.cfg.Model }

// NewWorkerAdapterFactory returns the daemon worker-surface AdapterFactory.
// It validates opencode is on PATH at creation time and constructs a
// WorkerAdapter using the resolved execution timeout. When
// skipPermissions is true, the adapter inserts
// --dangerously-skip-permissions (safe for containerized cloud workers;
// opt-in for local workers). lookPath locates the opencode binary (nil
// means exec.LookPath).
func NewWorkerAdapterFactory(skipPermissions bool, verbosity coreexecutor.Verbosity, lookPath iexecutor.LookPathFunc) iexecutor.AdapterFactory {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		binary := cfg.BinaryPath
		if binary == "" {
			binary = "opencode"
		}
		path, err := lookPath(binary)
		if err != nil {
			return nil, fmt.Errorf("opencode not found on PATH: %w", err)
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

// Execute builds the opencode-specific args and runs opencode via the
// generic cliexec primitive. The workspace argument is mandatory for
// reliable opencode operation: without `--dir`, opencode runs in the
// daemon's inherited cwd which is rarely the lease's worktree.
//
// An empty workspace is valid for in-process callers. Execute omits the
// `--dir` flag in that case.
func (a *WorkerAdapter) Execute(ctx context.Context, workspace string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	args := buildWorkerArgs(a.cfg.Model, a.cfg.SkipPermissions, workspace)
	exec := &cliexec.CLIExecutor{AdapterKind: "opencode",
		EnvAllowlist: a.cfg.EnvAllowlist,
		Binary:       a.cfg.Binary,
		Args:         args,
		Stdin:        false, // opencode takes the prompt as a trailing positional arg
		Timeout:      a.cfg.Timeout,
		Verbosity:    a.cfg.Verbosity,
	}
	return exec.Execute(ctx, workspace, quest)
}

// buildWorkerArgs constructs the opencode CLI args (without the trailing
// prompt — cliexec appends that) in the canonical order:
//
//	run [--dangerously-skip-permissions] [--dir <ws>] [-m <model>] --
//
// Bare model names (no provider segment, i.e. no '/') get the
// "opencode/" provider prefix so opencode resolves them via its own
// catalog rather than rejecting them as unknown.
func buildWorkerArgs(model string, skipPermissions bool, workspace string) []string {
	args := make([]string, 0, 8)
	args = append(args, "run")
	if skipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	if workspace != "" {
		args = append(args, "--dir", workspace)
	}
	if model != "" {
		args = append(args, "-m", applyProviderPrefix(model))
	}
	// End options before cliexec appends a prompt that may begin with '-'.
	return append(args, "--")
}

// applyProviderPrefix returns model verbatim when it already contains a
// provider segment (a literal `/`), otherwise prepends `opencode/` so
// opencode resolves the bare name via its own catalog.
func applyProviderPrefix(model string) string {
	if strings.Contains(model, "/") {
		return model
	}
	return "opencode/" + model
}
