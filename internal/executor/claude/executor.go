package claude

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// ClaudeCodeExecutor implements executor.Executor using the Claude CLI.
type ClaudeCodeExecutor struct {
	config Config
}

// NewClaudeCodeExecutor creates a ClaudeCodeExecutor with the given config.
func NewClaudeCodeExecutor(config Config) *ClaudeCodeExecutor {
	if config.BinaryPath == "" {
		config.BinaryPath = "claude"
	}
	return &ClaudeCodeExecutor{config: config}
}

// ConfiguredModel reports the model this executor passes to the CLI.
// It exists so registry-parity tests can verify model overrides flow into
// created adapters without exporting the whole config.
func (e *ClaudeCodeExecutor) ConfiguredModel() string { return e.config.Model }

// Execute generates a prompt, runs the Claude CLI, and parses output into events.
//
// Workspace precedence (highest first):
//  1. quest.Context.Extra["root"] — explicit per-request override.
//  2. workspace argument — the lease's workspace from the worker loop.
func (e *ClaudeCodeExecutor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	prompt, err := GeneratePrompt(quest)
	if err != nil {
		return nil, fmt.Errorf("generating prompt: %w", err)
	}

	workDir := workspace
	if root, ok := quest.Context.Extra["root"].(string); ok && root != "" {
		workDir = root
	}

	slog.Info("dispatch: executing claude CLI",
		"task_id", quest.Task.ID,
		"prompt_len", len(prompt),
		"root", workDir,
	)
	result := cliexec.Run(ctx, cliexec.WithInProcessTees(cliexec.Invocation{AdapterKind: "claude",
		EnvAllowlist:    e.config.EnvAllowlist,
		Binary:          e.config.BinaryPath,
		Args:            buildArgs(e.config),
		Stdin:           strings.NewReader(prompt),
		Dir:             workDir,
		Timeout:         e.config.Timeout,
		TaskToken:       quest.Credentials.TaskToken,
		StdoutTransform: NewStreamJSONTextWriter,
	}))
	slog.Info("dispatch: claude CLI result",
		"task_id", quest.Task.ID,
		"exit_code", result.ExitCode,
		"stdout_len", len(result.Stdout),
		"stderr_len", len(result.Stderr),
		"duration", result.Duration,
	)

	events := e.eventsFromResult(quest.Task.ID, result)
	ch := make(chan executor.Event, len(events))
	go func() {
		defer close(ch)
		for _, ev := range events {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func (e *ClaudeCodeExecutor) eventsFromResult(taskID string, result execproc.Result) []executor.Event {
	diagnostic := cliexec.NewDiagnostic("claude", e.config.BinaryPath)
	if failure, ok := cliexec.ProcessObservationEvent(taskID, "claude CLI", result); ok {
		return []executor.Event{failure}
	}
	switch result.Class {
	case execproc.Success, execproc.ExitError:
		// Success with exec.ErrWaitDelay still parses captured stdout normally:
		// cliexec.Run has already bounded grandchild pipe holds with WaitDelay.
		events := ParseOutput(result.Stdout)
		if result.ExitCode != 0 && !hasFailedEvent(events) {
			events = append(events, executor.FailedEvent{
				Action: executor.ActionFailed,
				TaskID: taskID,
				Reason: fmt.Sprintf("CLI exited with code %d: %s", result.ExitCode, result.Stderr),
			})
		}

		for i, ev := range events {
			switch e := ev.(type) {
			case executor.ProgressEvent:
				e.TaskID = taskID
				events[i] = e
			case executor.CompleteEvent:
				e.TaskID = taskID
				events[i] = e
			case executor.EscalateEvent:
				e.TaskID = taskID
				events[i] = e
			case executor.FailedEvent:
				if e.TaskID == "" {
					e.TaskID = taskID
					events[i] = e
				}
			}
		}

		return events
	case execproc.Timeout:
		return []executor.Event{executor.FailedEvent{
			Action: executor.ActionFailed,
			TaskID: taskID,
			Reason: fmt.Sprintf("CLI execution failed: claude CLI timed out after %s: %v", e.config.Timeout, diagnostic.Error(result.Err)),
		}}
	case execproc.Cancelled:
		return []executor.Event{executor.FailedEvent{
			Action: executor.ActionFailed,
			TaskID: taskID,
			Reason: fmt.Sprintf("CLI execution failed: claude CLI cancelled: %v", diagnostic.Error(result.Err)),
		}}
	case execproc.StartError:
		return []executor.Event{executor.FailedEvent{
			Action: executor.ActionFailed,
			TaskID: taskID,
			Reason: fmt.Sprintf("CLI execution failed: executing claude CLI %q: %v", diagnostic.Identity, diagnostic.Error(result.Err)),
		}}
	default:
		return []executor.Event{executor.FailedEvent{
			Action: executor.ActionFailed,
			TaskID: taskID,
			Reason: fmt.Sprintf("CLI execution failed: unclassified claude CLI result: %v", diagnostic.Error(result.Err)),
		}}
	}
}

func hasFailedEvent(events []executor.Event) bool {
	for _, ev := range events {
		if _, ok := ev.(executor.FailedEvent); ok {
			return true
		}
	}
	return false
}

// Compile-time check.
var _ executor.Executor = (*ClaudeCodeExecutor)(nil)
