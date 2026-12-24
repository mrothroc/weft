package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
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
	invocation := cliexec.WithInProcessTees(cliexec.Invocation{AdapterKind: coreexecutor.FreshProcessAdapter,
		EnvAllowlist: e.config.EnvAllowlist,
		Binary:       e.config.BinaryPath,
		Args:         buildArgs(e.config),
		Stdin:        strings.NewReader(prompt),
		Dir:          workDir,
		Timeout:      e.config.Timeout,
		TaskToken:    quest.Credentials.TaskToken,
	})
	// Keep the typed writer so the accumulated stream classification reaches
	// eventsFromResult. ParseOutput sees only the rendered capture, whose
	// operator signal preserves the class but not the structured markers the
	// retention mapping needs.
	var streamWriter *streamJSONTextWriter
	invocation.StdoutTransform = func(capture, tee io.Writer) io.Writer {
		streamWriter = newStreamJSONTextWriter(capture, tee)
		return streamWriter
	}
	result := cliexec.Run(ctx, invocation)
	var classified StreamFailure
	if streamWriter != nil {
		classified = streamWriter.failure
	}
	slog.Info("dispatch: claude CLI result",
		"task_id", quest.Task.ID,
		"exit_code", result.ExitCode,
		"stdout_len", len(result.Stdout),
		"stderr_len", len(result.Stderr),
		"duration", result.Duration,
	)

	events := e.eventsFromResult(quest.Task.ID, result, classified)
	if coreexecutor.FreshLaunchPrincipal(ctx) != "" && len(events) > 0 {
		last := len(events) - 1
		switch ev := events[last].(type) {
		case executor.CompleteEvent:
			if result.Class == execproc.Success && result.Err == nil {
				coreexecutor.ConfirmFreshLaunch(ctx)
			}
		case executor.FailedEvent:
			var start *execproc.StartFailureError
			if ev.Err == nil && result.Class == execproc.StartError && errors.As(result.Err, &start) {
				if proof := start.Proof(); proof != nil && proof.NotStarted && proof.DrainKnown {
					ev.Err = cliexec.NewDiagnostic(invocation.AdapterKind, e.config.BinaryPath).Error(result.Err)
					events[last] = ev
				}
			}
			// A failed exit can follow a completion-like line. Deliver the failure first.
			if result.Class == execproc.ExitError {
				events = events[last:]
			}
		}
	}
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

func environmentProblemEvents(taskID string, result execproc.Result) ([]executor.Event, bool) {
	problem, status := cliexec.DecodeEnvironmentProblem(result.Stdout, result.Stderr)
	switch status {
	case cliexec.EnvironmentProblemFound:
		event := cliexec.EnvironmentProblemFailedEvent(taskID, problem)
		event.Evidence = cliexec.BuildEvidence(result, "claude CLI")
		return []executor.Event{event}, true
	case cliexec.EnvironmentProblemMalformed:
		event := cliexec.MalformedEnvironmentProblemFailedEvent(taskID)
		event.Evidence = cliexec.BuildEvidence(result, "claude CLI")
		return []executor.Event{event}, true
	default:
		return nil, false
	}
}

func (e *ClaudeCodeExecutor) eventsFromResult(taskID string, result execproc.Result, classified StreamFailure) []executor.Event {
	diagnostic := cliexec.NewDiagnostic("claude", e.config.BinaryPath)
	if failure, ok := cliexec.ProcessObservationEvent(taskID, "claude CLI", result); ok {
		return []executor.Event{failure}
	}
	if events, ok := environmentProblemEvents(taskID, result); ok {
		return events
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
				}
				// A nonzero claude exit that ParseOutput recognized as a failure
				// must retain an engine-exit diagnostic so `weft run inspect` can
				// show it, exactly as the codex in-process recipe and the streaming
				// cliexec recipe do. BuildEngineExit owns the redaction and tail
				// policy; a stream classification supplies the typed reason and
				// neutral evidence code.
				if e.Err == nil && result.Class == execproc.ExitError {
					e.Err = retainEngineFailure(diagnostic, result, classified)
				}
				events[i] = e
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

// retainEngineFailure builds the retained engine-exit error for a FailedEvent
// from a nonzero claude exit so `weft run inspect` can show it, reusing
// cliexec.BuildEngineExit's shared redaction, tail bounding and summary. A
// stream-classified failure supplies its typed reason and neutral evidence
// code and is not legacy-retried; an unclassified fallback keeps the crash
// default and the legacy retry classification the streaming cliexec recipe
// would apply.
func retainEngineFailure(diagnostic cliexec.Diagnostic, result execproc.Result, classified StreamFailure) *coreexecutor.EngineExitError {
	reason, code := coreexecutor.EscalationReasonEngineCrash, ""
	legacyRetry := true
	if classified.Class != FailureClassNone {
		reason, code = streamFailureRetention(classified)
		legacyRetry = false
	}
	exit, _ := cliexec.BuildEngineExit(diagnostic, result, reason, code, legacyRetry)
	return exit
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
