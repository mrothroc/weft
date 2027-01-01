// Host composition adapts registered engine events for both placements. It never
// selects or reports a lease terminal itself; cancellation stops forwarding, and
// terminal events retain their typed meaning for the shared runner.

package runcomposition

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// ErrEmptyTaskSpec reports a lease that arrived with no task spec at all.
// It is distinct from a malformed spec, which surfaces the decoder error.
var ErrEmptyTaskSpec = errors.New("lease task spec is empty")

// managedRunPreamble frames every managed invocation, pool and ad hoc alike.
// It keeps the run local and asks for a commit the operator can keep: without
// the commit-message line, engines commit a bare subject on the retained
// branch. It sits outside the named-result instruction, whose single line the
// workflow prompt conformance contract freezes.
const managedRunPreamble = "Keep this run local. Do not push, create remote references, or publish through external services. The coordinator or operator handles integration.\n" +
	"Never stage or force-add new paths under the repository's .weft/ directory. Edits and deletions of tracked files there are allowed.\n" +
	"Leave declared outputs on disk for the runner to publish and finish an artifact-only turn without a commit. The commit instructions below apply only to deliverable changes.\n" +
	"Write a full commit message: a conventional-commit subject (type(scope): summary), a blank line, then a body explaining what changed and why. Follow any commit conventions the repository documents.\n" +
	cliexec.EnvironmentProblemInstruction + "\n" +
	cliexec.ImplementationVerificationInstruction

// EngineFactoryFromRegistry adapts registered engines for both placements.
func EngineFactoryFromRegistry(registry *iexecutor.ExecutorRegistry) worker.EngineFactory {
	return func(engineName string) (executor.RuntimeEngine, error) {
		if registry == nil {
			return nil, errors.New("executor registry unavailable")
		}
		if _, err := registry.Get(engineName); err != nil {
			return nil, fmt.Errorf("engine %q not registered: %w", engineName, err)
		}
		slog.Info("engine factory invoked", "engine", engineName)
		return executor.NewExecutorEngine(func(ctx context.Context, lease executor.TaskLease, workDir string) (<-chan executor.AdapterEvent, error) {
			slog.Info("engine adapter invoking executor",
				"engine", engineName,
				"task_id", lease.TaskID,
				"workspace", workDir,
				"model", lease.Contract.Model,
			)
			// An empty spec cannot be decoded at all, so it is refused as a typed
			// error rather than a raw JSON decoder failure.
			if len(bytes.TrimSpace(lease.TaskSpec)) == 0 {
				return nil, ErrEmptyTaskSpec
			}

			var exec iexecutor.Executor
			var err error
			if lease.StageExecution != nil {
				exec, err = registry.CreateForExecution(engineName, *lease.StageExecution)
			} else if lease.Contract.HasExecutionSettings() {
				base := lease
				if base.Contract.ExecutorDefaults == nil {
					base.Contract.ExecutorDefaults = registry.ExecutionDefaults()
				}
				stage, resolveErr := executor.ResolveExecution(base, nil)
				err = resolveErr
				if err == nil {
					exec, err = registry.CreateForExecution(engineName, *stage)
				}
			} else {
				exec, err = registry.Create(engineName, lease.Contract.Model)
			}
			if err != nil {
				if lease.StageExecution != nil || executor.IsEngineSelectionError(err) {
					return nil, nativeExecutionError(err)
				}
				ch := make(chan executor.AdapterEvent, 1)
				ch <- executor.AdapterEvent{
					Type:   "failed",
					Reason: fmt.Sprintf("execution failed: %v", err),
				}
				close(ch)
				return ch, nil
			}

			var quest iexecutor.Quest
			if err := json.Unmarshal(lease.TaskSpec, &quest); err != nil {
				ch := make(chan executor.AdapterEvent, 1)
				ch <- executor.AdapterEvent{
					Type:   "failed",
					Reason: fmt.Sprintf("failed to unmarshal task spec: %v", err),
				}
				close(ch)
				return ch, nil
			}

			// Runner-owned limits reach the prompt from the runner's own state:
			// the attempt deadline already armed on ctx, and the lease-wide
			// revision rounds. Never re-derive the timeout here.
			if deadline, ok := ctx.Deadline(); ok {
				quest.Limits.Deadline = deadline
			}
			if quest.Revision != nil {
				quest.Limits.RevisionUsed = quest.Revision.Attempt
				quest.Limits.RevisionLimit = max(0, lease.Contract.RevisionBudget)
				// Only a workflow lease can carry a stage-level revision cap, and
				// the executing stage is not reachable here; mark the count as
				// qualified instead of trying to recount it.
				quest.Limits.StageMayCapRevisions = lease.Workflow != nil
			}

			managedGit, managedErr := executor.ResolveManagedWorkspaceGit(ctx, workDir)
			if managedErr != nil {
				return nil, managedErr
			}
			if managedGit != nil {
				quest.Task.Description = cliexec.PrependNamedResultInstruction(quest.Task.Description)
				quest.Task.Description = cliexec.PrependEngineProcessRule(quest.Task.Description)
				quest.Task.Description = managedRunPreamble + "\n\n" + quest.Task.Description
			}
			ctx = cliexec.WithManagedLaunchGit(ctx, managedGit)

			// The token stays out of the serialized spec; it reaches the process
			// only as WEFT_TASK_TOKEN.
			if lease.TaskToken != "" {
				quest.Credentials.TaskToken = lease.TaskToken
			}

			// Workspace flows in as the explicit Execute argument — no more
			// WorkspaceSetter shim (removed in an earlier refactor).
			events, err := exec.Execute(ctx, workDir, &quest)
			if err != nil {
				if failure := executor.ProcessObservationFailure(err); failure != nil {
					return nil, failure
				}
				if lease.StageExecution != nil {
					return nil, nativeExecutionError(err)
				}
				ch := make(chan executor.AdapterEvent, 1)
				ch <- executor.AdapterEvent{
					Type:   "failed",
					Reason: fmt.Sprintf("execution failed: %v", err),
					Err:    err,
				}
				close(ch)
				return ch, nil
			}

			// Convert iexecutor.Event to executor.AdapterEvent.
			//
			// Buffer matches the upstream executor event channel
			// (internal/executor/stdio/executor.go
			// `make(chan Event, 16)`). A 1-slot proxy
			// backpressured the executor under bursts of progress events
			// — a prior code review identified this as a performance
			// issue. The forwarder goroutine drains in-order, so the
			// larger buffer is purely about smoothing burst back-pressure,
			// not changing semantics.
			ch := make(chan executor.AdapterEvent, 16)
			if lease.StageExecution == nil {
				finish := executor.TrackEngineDrain(ctx)
				go func() { defer finish(); forwardEngineEvents(ctx, events, ch) }()
			} else {
				forwarded := make(chan executor.AdapterEvent, 16)
				finishForward := executor.TrackEngineDrain(ctx)
				go func() { defer finishForward(); forwardEngineEvents(ctx, events, forwarded) }()
				finishNative := executor.TrackEngineDrain(ctx)
				go func() {
					defer finishNative()
					defer func() {
						if ctx.Err() != nil {
							for range forwarded {
							}
							for range events {
							}
						}
						close(ch)
					}()
					for ev := range forwarded {
						// Cancellation discards the unpublished suffix; published events remain a prefix.
						if ctx.Err() != nil {
							return
						}
						select {
						case ch <- ev:
						case <-ctx.Done():
							return
						}
					}
				}()
			}
			return ch, nil
		}), nil
	}
}

// combineInternalEvidence joins iexecutor.Evidence entries into the
// "\n---\n"-delimited Output string the daemon exposes via AdapterEvent.
// It iterates the source slice directly rather than first projecting it
// into []executor.AdapterEvidence — the projection was pure allocation
// overhead because combineAdapterEvidence only ever reads the Content
// field. Confirmed by BenchmarkCombineEvidence.
func CombineInternalEvidence(evidence []iexecutor.Evidence) string {
	if len(evidence) == 0 {
		return ""
	}
	var b strings.Builder
	for i, e := range evidence {
		if i > 0 {
			b.WriteString("\n---\n")
		}
		b.WriteString(e.Content)
	}
	return b.String()
}

func CombineAdapterEvidence(evidence []executor.AdapterEvidence) string {
	if len(evidence) == 0 {
		return ""
	}
	var b strings.Builder
	for i, e := range evidence {
		if i > 0 {
			b.WriteString("\n---\n")
		}
		b.WriteString(e.Content)
	}
	return b.String()
}

func forwardEngineEvents(ctx context.Context, events <-chan iexecutor.Event, ch chan<- executor.AdapterEvent) {
	defer close(ch)
	for {
		var event iexecutor.Event
		select {
		case <-ctx.Done():
			return
		case next, ok := <-events:
			if !ok {
				return
			}
			event = next
		}
		var converted executor.AdapterEvent
		switch ev := event.(type) {
		case iexecutor.NativeSessionEvent:
			session := ev.Session
			converted = executor.AdapterEvent{Type: "native_session", Session: &session}
		case iexecutor.ProgressEvent:
			converted = executor.AdapterEvent{
				Type:       "progress",
				Percentage: ev.Percentage,
				Message:    ev.Message,
				Output:     ev.Output,
			}
		case iexecutor.CompleteEvent:
			var evidence []executor.AdapterEvidence
			for _, e := range ev.Evidence {
				evidence = append(evidence, executor.AdapterEvidence{
					Type:    string(e.Type),
					Content: e.Content,
					Source:  e.Source,
				})
			}
			converted = executor.AdapterEvent{
				Type:     "complete",
				Evidence: evidence,
				Output:   CombineAdapterEvidence(evidence),
			}
		case iexecutor.EscalateEvent:
			converted = executor.AdapterEvent{Type: "escalate", Question: ev.Question, Options: slices.Clone(ev.Options)}
		case iexecutor.FailedEvent:
			converted = executor.AdapterEvent{
				Type:   "failed",
				Err:    nativeExecutionError(ev.Err),
				Reason: ev.Reason,
				Output: CombineInternalEvidence(ev.Evidence),
			}
		default:
			continue
		}
		select {
		case <-ctx.Done():
			return
		case ch <- converted:
		}
	}
}

func nativeExecutionError(err error) error {
	var resume *iexecutor.SessionResumeError
	if errors.As(err, &resume) {
		return &executor.SessionContinuityError{Reason: "SESSION_RESUME_UNAVAILABLE", Message: resume.Error(), Err: err}
	}
	return err
}
