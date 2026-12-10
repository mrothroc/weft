package service

import (
	"context"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func WithExecutionPreconditionFactory(factory func(storage.Store) ExecutionPreconditionEvaluator) TaskServiceOption {
	return func(s *TaskService) { s.executionPrecondFactory = factory }
}

// Keep service policy, the shared claim/completion pipelines and their effects
// inside the provider's single admitted writer. Stores without this optional
// capability retain their existing behavior; they cannot advertise scheduler v1.
func taskLifecycleOperation(s *TaskService, ctx context.Context, id, operation string, fn func(*TaskService) (*model.Task, error)) (*model.Task, error) {
	port, ok := s.deps.CRUD.Store.(storage.TaskLifecycleAdmissionStore)
	if !ok {
		return fn(s)
	}
	var out *model.Task
	err := port.WithTaskLifecycleAdmission(ctx, id, operation, func(tx storage.Store) error {
		if tx == nil {
			var e error
			out, e = fn(s)
			return e
		}
		// An ambient admission already uses this transaction. Rebinding it
		// would discard transaction-local audit decorators (including the
		// completion-lock ceremony's mandatory claim audit).
		bound := s
		if s.inTransaction == nil {
			bound = s.InTransaction(tx)
		}
		bound = bound.bindAdmittedPolicies()

		var e error
		out, e = fn(bound)
		return e
	})
	return out, err
}
