package runtimeinit

import (
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// NewRootTaskService builds the task service used by bootstrap and embedded
// admission, with their prerequisite policy and configured claim authorship.
func NewRootTaskService(store storage.Store, projectRoot string, enforceClaimAuthorship bool) *service.TaskService {
	definitions := service.NewWorkflowProcessDefinitionLookup(store, projectRoot)
	opts := []service.TaskServiceOption{
		service.WithPrerequisitePolicy(service.NewSDLCPrerequisitePolicy(service.WithPrerequisiteReleaseStore(store), service.WithPrerequisiteProcessDefinitions(definitions))),
	}
	if enforceClaimAuthorship {
		opts = append(opts, service.WithClaimAuthorshipEnforcement())
	}
	return newRootTaskService(store, projectRoot, definitions, opts...)
}

// NewDaemonTaskService resolves completion against the daemon's selected
// project root, which may differ from the store root after worker registration.
func NewDaemonTaskService(store storage.Store, projectRoot string, extra ...service.TaskServiceOption) *service.TaskService {
	definitions := service.NewWorkflowProcessDefinitionLookup(store, projectRoot)
	opts := []service.TaskServiceOption{service.WithCompletionDefinitions(definitions)}
	return newRootTaskService(store, projectRoot, definitions, append(opts, extra...)...)
}

// newRootTaskService owns transition policy wiring for both callers. The
// factories rebuild policy against the admitted transaction's storage ports.
func newRootTaskService(store storage.Store, projectRoot string, definitions *service.WorkflowProcessDefinitionLookup, extra ...service.TaskServiceOption) *service.TaskService {
	opts := []service.TaskServiceOption{
		service.WithWorkflowStateDefinitions(definitions),
		service.WithPreconditionEvaluator(NewTaskPreconditionEvaluator(store, definitions)),
		service.WithUpdateAndTransitionPolicyFactory(func(tx storage.Store) service.PreconditionEvaluator {
			lookup := service.NewWorkflowProcessDefinitionLookup(tx, projectRoot)
			return NewTaskPreconditionEvaluator(tx, lookup)
		}),
		service.WithExecutionPreconditionEvaluator(NewExecutionPreconditionEvaluator(store)),
		service.WithExecutionPreconditionFactory(func(tx storage.Store) service.ExecutionPreconditionEvaluator {
			return NewExecutionPreconditionEvaluator(tx)
		}),
	}
	return service.NewTaskService(service.DepsFromFullStore(store), append(opts, extra...)...)
}
