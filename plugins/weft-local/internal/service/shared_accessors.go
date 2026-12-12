package service

import (
	"context"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func (s *ReleaseService) SharedHandlerStore() storage.ReleaseStore {
	return s.store
}

func (s *ReleaseDependencyService) SharedHandlerStore() storage.ReleaseDependencyStore {
	return s.store
}

// TaskSharedHandlerCollaborators groups the TaskService internals needed to
// wire the shared task handler without positional tuple unpacking.
type TaskSharedHandlerCollaborators struct {
	ImplementationEntryCheck func(context.Context, *model.Task) error
	Tasks                    storage.TaskStore
	Lifecycle                storage.TaskLifecycleStore
	StatusLog                storage.StatusLogStore
	WorkLog                  storage.WorkLogStore
	Agents                   storage.AgentStore
	Projects                 storage.ProjectStore
	Resolver                 *process.ProcessResolver
	DesignCheck              func(task *model.Task, force bool) error
	TransitionCheck          func(ctx context.Context, task *model.Task, to model.TaskStatus) error
	PrerequisiteCheck        func(ctx context.Context, task *model.Task, force bool) (PrerequisiteResult, error)
	ClaimAuthorshipCheck     func(ctx context.Context, task *model.Task, claimant string, waiver shared.ClaimWaiver) (serviceapi.ClaimAuthorshipResult, error)
}

func (s *TaskService) SharedHandlerCollaborators() TaskSharedHandlerCollaborators {
	c := TaskSharedHandlerCollaborators{
		ImplementationEntryCheck: func(ctx context.Context, task *model.Task) error {
			return s.checkImplementationEntry(ctx, task, model.TaskStatusInProgress, taskMutationPolicy{}, nil, func() error { return nil })
		},
		Tasks:                s.deps.CRUD.Store,
		Lifecycle:            s.deps.Lifecycle.LifecycleStore,
		StatusLog:            s.deps.Audit.StatusLog,
		WorkLog:              s.deps.Audit.WorkLog,
		Agents:               s.deps.Lifecycle.AgentStore,
		Projects:             s.deps.Process.ProjectStore,
		Resolver:             s.deps.Process.ProcessResolver,
		TransitionCheck:      s.checkClaimTransition,
		ClaimAuthorshipCheck: s.evaluateClaimAuthorship,
	}
	if s.deps.Process.Orchestrator == nil && s.deps.Process.PrerequisitePolicy != nil {
		c.PrerequisiteCheck = s.deps.Process.PrerequisitePolicy.CheckPrerequisites
	}
	return c
}
