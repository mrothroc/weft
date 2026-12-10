package service

import (
	"context"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func (s *TaskService) completeThroughSharedHandler(ctx context.Context, taskID, agentID, summary string, command TaskCompletionCommand) (*model.Task, error) {
	h := sharedtasks.New(sharedtasks.LocalDeps{
		TaskStore:      s.deps.CRUD.Store,
		LifecycleStore: s.deps.Lifecycle.LifecycleStore,
		AgentStore:     s.deps.Lifecycle.AgentStore,
	})
	// Preserve TaskService's read/status/strict-owner ordering and optional
	// summary. The direct adapter's coordinator/lock policy is a different
	// contract; it must not silently replace the service's existing policy.
	h.CompletionInputCheck = func(_, _, _ string) error { return nil }
	h.Auth = completionAuthorizer{service: s}
	process := &serviceCompletionProcess{ProcessResolver: h.Process, service: s, target: command.TargetStatus}
	h.Process = process
	// Local prerequisites belong to Claim. Do not install completion provenance:
	// other plugins independently own that optional shared-handler policy.
	store := &completionTaskStore{TaskStore: h.Store, service: s, process: process, runCompletion: command.RunCompletion}
	h.Store = store
	h.Audit = completionAudit{auditor: s.taskAuditor()}
	h.Agents = completionAgents{AgentSink: h.Agents, logger: s.logger}
	if _, err := h.Complete(ctx, taskID, summary, shared.Actor{AgentID: agentID}); err != nil {
		return nil, claimModelError(err)
	}
	// Return the full model from the actual write, including body metadata.
	// A second read could fail after a successful completion or observe a reopen.
	return store.result, nil
}

// completionTaskStore translates the shared write into TaskService's existing
// lifecycle field effect: clear the runtime claim, preserve the durable owner.
// It is invocation-local; the handler still owns validation, OCC, and auditing.
type completionTaskStore struct {
	shared.TaskStore
	service       *TaskService
	process       *serviceCompletionProcess
	runCompletion *taskaudit.RunCompletion
	result        *model.Task
}

func (s *completionTaskStore) GetTask(ctx context.Context, id string) (*shared.Task, error) {
	task, err := s.service.getTaskForLifecycle(ctx, id)
	s.result = task // also the full snapshot returned by an idempotent retry
	return sharedtasks.FromModelTask(task), err
}

func (s *completionTaskStore) UpdateLifecycleWithAudit(ctx context.Context, id string, patch shared.LifecyclePatch) (*shared.Task, error) {
	// Only Handler.Complete calls this adapter: it checks GetTask and always supplies ExpectedUpdatedAt.
	target := model.TaskStatus(*patch.Status)
	current := s.result
	definition := s.process.definition
	if len(MatchingPreconditionChecks(definition.Preconditions, string(current.Status), string(target))) != 0 {
		if s.service.executionPrecondEval == nil {
			return nil, fmt.Errorf("completion precondition evaluator unavailable: %w", model.ErrServiceUnavailable)
		}
		if err := s.service.executionPrecondEval(ctx, current, definition, string(current.Status), string(target)); err != nil {
			return nil, err
		}
	}
	p := completionLifecyclePatch(target, *patch.ExpectedUpdatedAt)
	// Use the handler's completion clock for both its result and the stored row.
	// Handler.Complete always sets CompletedAt.Set with a non-nil Value pointing to its clock result.
	p.completedAt = &patch.CompletedAt.Value
	// The local owner-preservation policy changes lifecycle field effects, not
	// audit intent. Copy every audit field, including the per-call output receipt.
	p.audit = storage.TaskLifecycleAudit{WriteStatusHistory: patch.WriteStatusHistory, ChangedBy: patch.ChangedBy, ChangeReason: patch.ChangeReason, StatusHistoryRecorded: patch.StatusHistoryRecorded, RunCompletion: s.runCompletion}
	result, err := s.service.updateTaskLifecycle(ctx, id, p)
	if err != nil {
		return nil, fmt.Errorf("completing task: %w", err)
	}
	s.result = result
	return sharedtasks.FromModelTask(result), nil
}

// Status history for completion is now written by the atomic store operation.
// These sinks must still propagate errors for any caller that invokes them;
// the former unconditional nil masked the auditor's swallowed write failure.
type completionAudit struct{ auditor taskAuditor }

func (a completionAudit) RecordStatus(ctx context.Context, id string, from, to shared.Status, by, reason string) error {
	return a.auditor.logTransition(ctx, id, model.TaskStatus(from), model.TaskStatus(to), by, reason)
}
func (a completionAudit) RecordWork(ctx context.Context, id, agent, event, summary string) error {
	return a.auditor.logWorkEvent(ctx, id, agent, event, summary)
}

type completionAgents struct {
	shared.AgentSink
	logger *slog.Logger
}

func (a completionAgents) IncrementCompleted(ctx context.Context, agent string) error {
	err := a.AgentSink.IncrementCompleted(ctx, agent)
	if err != nil {
		// NewTaskService initializes the logger; completeThroughSharedHandler passes it through unchanged.
		a.logger.Warn("failed to increment agent tasks completed", "agent", agent, "error", err)
	}
	return err
}
