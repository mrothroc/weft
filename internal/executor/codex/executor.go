// Package codex implements executor.Executor using the Codex CLI.
package codex

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// CodexConfig holds configuration for the Codex CLI executor.
type CodexConfig struct {
	EnvAllowlist []string
	RunPaths     cliexec.RunEnvironmentPaths
	BinaryPath   string        // default: "codex"
	Model        string        // optional --model flag
	SandboxMode  string        // default: "workspace-write" (options: read-only, workspace-write, danger-full-access)
	Timeout      time.Duration // zero inherits the parent context
	WorkDir      string        // optional -C flag
}

// DefaultConfig returns a CodexConfig with sensible defaults.
func DefaultConfig() CodexConfig {
	return CodexConfig{
		BinaryPath:  "codex",
		SandboxMode: defaultSandbox,
	}
}

// CodexExecutor implements executor.Executor using the Codex CLI.
type CodexExecutor struct {
	config CodexConfig
}

// Compile-time check.
var _ executor.Executor = (*CodexExecutor)(nil)

// NewAdapterFactory returns the in-process (host single-shot dispatch) AdapterFactory:
// it creates CodexExecutors that build a structured prompt, run codex
// one-shot via cliexec.Run with a bounded timeout, and map results to a
// single terminal event. The daemon worker surface uses
// NewWorkerAdapterFactory instead — see that constructor for the recipe
// differences and why they are deliberately not merged.
//
// lookPath locates the codex binary (nil means exec.LookPath); the factory
// validates the binary exists at creation time, returning a clear error if
// codex is not installed.
//
// The factory honors cfg.WorkDir on the in-process surface via
// CodexConfig.WorkDir: it flows into `codex exec -C <dir>` as the
// adapter-level default. Per-request workspace and quest root still override
// it per Execute's existing workspace precedence.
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
		sandbox, err := resolveSandbox(cfg.Sandbox)
		if err != nil {
			return nil, err
		}
		config.SandboxMode = sandbox
		if cfg.WorkDir != "" {
			config.WorkDir = cfg.WorkDir
		}

		// Verify the binary is available.
		path, err := lookPath(config.BinaryPath)
		if err != nil {
			return nil, fmt.Errorf("codex CLI not found on PATH: %w (install from https://github.com/openai/codex)", err)
		}
		config.BinaryPath = path

		if cfg.Invocation != nil {
			return newSessionExecutor(cfg, path, false, coreexecutor.VerbosityDefault)
		}
		return NewCodexExecutor(config), nil
	}
}

// NewWorkerAdapterFactory returns the daemon worker-surface AdapterFactory.
// It preserves the worker's historical contract, which differs from the
// in-process CodexExecutor recipe on purpose:
//
//   - stdin payload is the lease's marshalled Quest JSON (the
//     cliexec default), not the structured markdown prompt;
//   - events stream (progress + verbosity routing via cliexec.CLIExecutor)
//     instead of a single one-shot terminal event;
//   - terminal-event mapping is cliexec's (ErrWaitDelay → CompleteEvent;
//     timeout/cancel → channel close without terminal event), not
//     CodexExecutor's (both → FailedEvent). Consumers of the worker stream
//     (core/executor.ExecutorEngine) already treat "closed without
//     completion" as failure, and flipping either mapping changes
//     daemon-visible failure reasons and retry classification, so the
//     divergence is documented here rather than converged.
//
// Unlike the historical internal/cli construction, the factory honors
// cfg.Model (the per-lease model override flows into `codex exec -m`) and
// cfg.Sandbox (daemon.yaml's executor sandbox flows into Codex's sandbox_mode;
// empty keeps the historical workspace-write default). The worker surface
// intentionally does not carry cfg.WorkDir: cliexec.CLIExecutor's cwd is the
// per-lease workspace, so there is no adapter-level `-C` default on this
// surface. The in-process surface honors cfg.WorkDir via CodexConfig.WorkDir.
func NewWorkerAdapterFactory(verbosity coreexecutor.Verbosity, lookPath executor.LookPathFunc) executor.AdapterFactory {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		binary := cfg.BinaryPath
		if binary == "" {
			binary = "codex"
		}
		path, err := lookPath(binary)
		if err != nil {
			return nil, fmt.Errorf("codex not found on PATH: %w", err)
		}
		if cfg.Invocation != nil {
			return newSessionExecutor(cfg, path, true, verbosity)
		}
		sandbox, err := resolveSandbox(cfg.Sandbox)
		if err != nil {
			return nil, err
		}
		cli := cliexec.CLIExecutor{AdapterKind: "codex",
			EnvAllowlist: cfg.EnvAllowlist,
			Binary:       path,
			CheckBinary:  checkCodexBinary,
			Args:         buildCodexArgs(codexArgs{sandbox: sandbox, model: cfg.Model}),
			Timeout:      cfg.ExecutionTimeout,
			Stdin:        true,
			Verbosity:    verbosity,
		}
		if sandbox == defaultSandbox {
			cli.PrepareArgs = prepareWorkerArgs
		}
		return &cli, nil
	}
}

// NewCodexExecutor creates a CodexExecutor with the given config.
func NewCodexExecutor(config CodexConfig) *CodexExecutor {
	if config.BinaryPath == "" {
		config.BinaryPath = "codex"
	}
	if config.SandboxMode == "" {
		config.SandboxMode = defaultSandbox
	}
	return &CodexExecutor{config: config}
}

// ConfiguredModel reports the model this executor passes to the CLI.
// It exists so registry-parity tests can verify model overrides flow into
// created adapters without exporting the whole config.
func (e *CodexExecutor) ConfiguredModel() string { return e.config.Model }

// ConfiguredSandbox reports the sandbox mode this executor passes to the CLI
// (`-c sandbox_mode`). It exists so registry-parity tests can verify
// the configured sandbox flows into created adapters without exporting the
// whole config.
func (e *CodexExecutor) ConfiguredSandbox() string { return e.config.SandboxMode }

// ConfiguredWorkDir reports the adapter-level default working directory this
// executor passes to the CLI (`codex exec -C <dir>`) when no per-request
// workspace or quest root overrides it. It exists so registry-parity tests can
// verify the configured work_dir flows into created adapters without exporting
// the whole config.
func (e *CodexExecutor) ConfiguredWorkDir() string { return e.config.WorkDir }

// Execute generates a prompt from the quest, runs the Codex CLI, and returns events.
//
// Workspace precedence (highest first):
//  1. quest.Context.Extra["root"] — legacy direct-adapter override.
//     Managed dispatch removes this field before supplying its workspace.
//  2. workspace argument — the lease's workspace from the worker loop.
//  3. CodexConfig.WorkDir — adapter-level default.
func (e *CodexExecutor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	sandbox, err := resolveSandbox(e.config.SandboxMode)
	if err != nil {
		return nil, err
	}
	prompt := cliexec.BuildQuestPrompt(quest)

	workDir := e.config.WorkDir
	if workspace != "" {
		workDir = workspace
	}
	if root, ok := quest.Context.Extra["root"].(string); ok && root != "" {
		workDir = root
	}

	if workDir != "" {
		absolute, err := filepath.Abs(workDir)
		if err != nil {
			return nil, err
		}
		workDir = absolute
	}

	managed, err := resolveManagedWorkspace(ctx, workDir, sandbox)
	if err != nil {
		return nil, err
	}
	options := codexArgs{sandbox: sandbox, model: e.config.Model, workDir: workDir, workspace: managed.launchOverrides()}
	args := buildCodexArgs(options)

	slog.Debug("executing codex CLI", "binary", cliexec.NewDiagnostic("codex", e.config.BinaryPath).Identity, "args", args)
	inv, release := prepareInProcess(ctx, cliexec.Invocation{AdapterKind: "codex", GitWorkspace: workDir,
		EnvAllowlist: e.config.EnvAllowlist,
		RunPaths:     e.config.RunPaths,
		Binary:       e.config.BinaryPath,
		CheckBinary:  checkCodexBinary,
		Args:         args,
		Dir:          workDir,
		Stdin:        strings.NewReader(prompt),
		Timeout:      e.config.Timeout,
		TaskToken:    quest.Credentials.TaskToken,
	}, options, managed)
	defer release()
	result := cliexec.Run(ctx, inv)

	ch := make(chan executor.Event, 1)
	ch <- e.eventFromResult(quest.Task.ID, result)
	close(ch)
	return ch, nil
}

func codexEnvironmentProblemFailure(taskID string, result execproc.Result) (executor.Event, bool) {
	problem, status := cliexec.DecodeEnvironmentProblem(result.Stdout, result.Stderr)
	switch status {
	case cliexec.EnvironmentProblemFound:
		event := cliexec.EnvironmentProblemFailedEvent(taskID, problem)
		event.Evidence = cliexec.BuildEvidence(result, "codex exec")
		return event, true
	case cliexec.EnvironmentProblemMalformed:
		event := cliexec.MalformedEnvironmentProblemFailedEvent(taskID)
		event.Evidence = cliexec.BuildEvidence(result, "codex exec")
		return event, true
	default:
		return nil, false
	}
}

func (e *CodexExecutor) eventFromResult(taskID string, result execproc.Result) executor.Event {
	diagnostic := cliexec.NewDiagnostic("codex", e.config.BinaryPath)
	if failure, ok := cliexec.ProcessObservationEvent(taskID, "codex exec", result); ok {
		return failure
	}
	if failed, ok := codexEnvironmentProblemFailure(taskID, result); ok {
		return failed
	}
	switch result.Class {
	case execproc.Success:
		if result.Err == nil {
			return executor.CompleteEvent{
				Action:   executor.ActionComplete,
				TaskID:   taskID,
				Evidence: cliexec.BuildEvidence(result, "codex exec"),
			}
		}
		// Preserve the codex characterization anchor:
		// TestCharacterization_WaitDelaySet expects a FailedEvent mentioning
		// WaitDelay. This deliberately diverges from CLIExecutor's
		// ErrWaitDelay-to-Complete mapping.
		//
		// A5 registry-unification adjudication (kept divergent, documented):
		// an ErrWaitDelay success means codex exited 0 but leaked a
		// grandchild that still held the output pipes when WaitDelay
		// expired. The in-process recipe treats that conservatively as a
		// failure (output may be truncated and something it spawned is
		// still running); cliexec's streaming recipe (the daemon worker
		// surface) maps it to CompleteEvent because the exit code was 0
		// and worker output flows through the live progress ring, not the
		// final capture. Flipping either side changes surface-visible
		// success/failure semantics, so both are kept and documented.
		return executor.FailedEvent{
			Action:       executor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("CLI execution failed: executing codex CLI %q: %v", diagnostic.Identity, diagnostic.Error(result.Err)),
			AttemptCount: 1,
		}
	case execproc.ExitError:
		// Retain the engine failure through the same redaction, tail bounding
		// and classification as cliexec's streaming recipe, so run inspect can
		// show it. The recipe has no ClassifyExit hook, so the retained
		// diagnostic is the crash default with the legacy retry classification
		// cliexec would also apply to codex.
		engineExit, redacted := cliexec.BuildEngineExit(diagnostic, result, coreexecutor.EscalationReasonEngineCrash, "", true)
		return executor.FailedEvent{
			Action:       executor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("codex exited with code %d: %s", result.ExitCode, redacted.Stderr),
			AttemptCount: 1,
			Evidence:     cliexec.BuildEvidence(redacted, "codex exec"),
			Err:          engineExit,
		}
	case execproc.Timeout:
		// A5 registry-unification adjudication (kept divergent, documented):
		// the in-process recipe emits an explicit FailedEvent("timed out")
		// so the synchronous host single-shot dispatch caller gets a precise reason.
		// The streaming cliexec recipe (worker surface, opencode both
		// surfaces) instead closes the channel without a terminal event —
		// its consumers (core/executor.ExecutorEngine) treat
		// the missing completion as failure, and converging would change
		// daemon-visible failure reasons and retry classification
		// (FailedEvent maps to a Fatal ExecutionError; a missing-completion
		// error does not). See cliexec.(*CLIExecutor).emitTerminal.
		return executor.FailedEvent{
			Action:       executor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("CLI execution failed: codex CLI timed out after %s: %v", e.config.Timeout, diagnostic.Error(result.Err)),
			AttemptCount: 1,
		}
	case execproc.Cancelled:
		return executor.FailedEvent{
			Action:       executor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("CLI execution failed: codex CLI cancelled: %v", diagnostic.Error(result.Err)),
			AttemptCount: 1,
		}
	case execproc.StartError:
		return executor.FailedEvent{
			Action:       executor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("CLI execution failed: executing codex CLI %q: %v", diagnostic.Identity, diagnostic.Error(result.Err)),
			AttemptCount: 1,
		}
	default:
		return executor.FailedEvent{
			Action:       executor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("CLI execution failed: unclassified codex CLI result: %v", diagnostic.Error(result.Err)),
			AttemptCount: 1,
		}
	}
}
