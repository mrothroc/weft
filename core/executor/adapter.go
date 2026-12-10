package executor

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"wefthq.dev/weft/core/gate"
)

// ExecuteFunc is a function that executes a leased task and returns events.
// This bridges the internal/executor.Executor interface into core/executor
// without an import dependency. The caller provides a function that wraps
// their concrete Executor.Execute() call.
//
// The returned channel emits AdapterEvent values and is closed when done.
type ExecuteFunc func(ctx context.Context, lease TaskLease, workDir string) (<-chan AdapterEvent, error)

// AdapterEvent is a simplified event type for the adapter. It mirrors
// internal/executor's event types without importing them.
type AdapterEvent struct {
	Session *AffinitySession
	Err     error
	Type    string // "complete", "failed", "escalate", "progress"

	// Complete fields
	Evidence []AdapterEvidence

	// Failed fields
	Reason string

	// Escalate fields
	Question string
	Options  []string

	// Progress fields
	Percentage int
	Message    string
	Output     string
}

// AdapterEvidence holds output evidence from a completed execution.
type AdapterEvidence struct {
	Type    string // "command", "file", "test"
	Content string
	Source  string
}

// ExecutorEngine adapts an executor function into a RuntimeEngine.
// It consumes the event channel and maps events to gate.StageOutput
// (on completion) or errors (on failure/escalation).
type ExecutorEngine struct {
	execFunc ExecuteFunc
	mu       sync.RWMutex
	output   string
}

var _ RuntimeEngine = (*ExecutorEngine)(nil)
var _ OutputTailer = (*ExecutorEngine)(nil)

// NewExecutorEngine creates an adapter that wraps the given execute function.
func NewExecutorEngine(fn ExecuteFunc) *ExecutorEngine {
	return &ExecutorEngine{execFunc: fn}
}

// Execute calls the wrapped function, consumes events, and returns
// gate.StageOutput on success or an error on failure/escalation.
func (e *ExecutorEngine) Execute(ctx context.Context, lease TaskLease, ws *Workspace) (gate.StageOutput, error) {
	finishDrain := TrackEngineDrain(ctx)
	defer finishDrain()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workDir := ""
	if ws != nil {
		workDir = ws.RootDir
	}
	ctx = withManagedWorkspaceInvocation(ctx, ws, LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration})
	ch, err := e.execFunc(ctx, lease, workDir)
	if err != nil {
		return gate.StageOutput{}, fmt.Errorf("executor engine: start: %w", err)
	}

	defer func() {
		cancel()
		for range ch {
		}
	}()
	for ev := range ch {
		switch ev.Type {
		case "native_session":
			if ev.Session == nil {
				return gate.StageOutput{}, fmt.Errorf("native session is missing")
			}
			if err := observeSession(ctx, *ev.Session); err != nil {
				return gate.StageOutput{}, err
			}
		case "complete":
			// Prefer "output" evidence (stdout only) as the primary content.
			// Fall back to concatenating all evidence if no "output" type is found.
			var content string
			var hasOutput bool
			for _, evidence := range ev.Evidence {
				if evidence.Type == "output" {
					content = evidence.Content
					hasOutput = true
					break
				}
			}
			if !hasOutput {
				for _, evidence := range ev.Evidence {
					if content != "" {
						content += "\n---\n"
					}
					content += evidence.Content
				}
			}
			e.setOutputTail(content)
			return gate.StageOutput{
				Stage: "execute",
				Data:  content,
			}, nil

		case "failed":
			if ev.Output != "" {
				e.setOutputTail(ev.Output)
			}
			if ev.Err != nil {
				return gate.StageOutput{}, ev.Err
			}
			return gate.StageOutput{}, &ExecutionError{
				Reason: ev.Reason,
				Fatal:  true,
			}

		case "escalate":
			if ev.Output != "" {
				e.setOutputTail(ev.Output)
			}
			return gate.StageOutput{}, &EscalationError{
				Question: ev.Question,
				Options:  slices.Clone(ev.Options),
			}

		case "progress":
			if ev.Output != "" {
				e.setOutputTail(ev.Output)
			}
		}
	}

	return gate.StageOutput{}, fmt.Errorf("executor engine: no completion event received")
}

// OutputTail returns the latest executor output tail observed while the engine
// was running. The returned value is safe to read concurrently.
func (e *ExecutorEngine) OutputTail() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.output
}

func (e *ExecutorEngine) setOutputTail(output string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.output = output
}

// ExecutionError represents a failed execution.
type ExecutionError struct {
	Reason string
	Fatal  bool
}

func (e *ExecutionError) Error() string {
	return fmt.Sprintf("execution failed: %s", e.Reason)
}

// EscalationError represents an escalation from the executor.
type EscalationError struct {
	Question string
	Options  []string
}

func (e *EscalationError) Error() string {
	if e == nil {
		return "escalation: missing details"
	}
	return fmt.Sprintf("escalation: %s", e.Question)
}
