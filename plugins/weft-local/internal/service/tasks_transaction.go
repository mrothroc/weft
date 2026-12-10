package service

import (
	"context"
	"fmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// InTransaction preserves process policy while rebinding every persistence port
// to the caller's guarded transaction. Internal audit callbacks join it directly.
func (s *TaskService) InTransaction(store storage.Store) *TaskService {
	copy := *s
	copy.deps = DepsFromFullStore(store)
	copy.deps.Process = s.deps.Process
	if s.deps.Process.DefaultBacklog != nil {
		copy.deps.Process.DefaultBacklog, _ = store.(storage.DefaultBacklogEnsurer)
	}
	copy.deps.Process.ProjectStore = store
	copy.deps.Process.JourneyStore = store
	copy.deps.Process.EpicStore = store
	if policy, ok := s.deps.Process.PrerequisitePolicy.(*SDLCPrerequisitePolicy); ok && policy != nil {
		bound := *policy
		bound.releaseStore = store
		if lookup, ok := policy.processDefinitions.(interface {
			InTransaction(storage.Store) ProcessDefinitionLookup
		}); ok {
			bound.processDefinitions = lookup.InTransaction(store)
		}
		copy.deps.Process.PrerequisitePolicy = &bound
	}
	// Completion resolution reads project metadata through the same transaction;
	// retaining the root lookup here deadlocks SQLite's single connection.
	copy.completionDefinitions = nil
	if lookup, ok := s.completionDefinitions.(*WorkflowProcessDefinitionLookup); ok && lookup != nil {
		copy.completionDefinitions = lookup.rebind(store)
	}

	copy.inTransaction = store
	if s.executionPrecondFactory != nil {
		copy.executionPrecondEval = s.executionPrecondFactory(store)
	}
	if s.escalationPause != nil {
		copy.escalationPause, _ = store.(storage.EscalationPauseStore)
	}
	return &copy
}
func (s *TaskService) auditTransaction(ctx context.Context, fn func(storage.Store) error) error {
	if s.inTransaction != nil {
		return fn(s.inTransaction)
	}
	return s.deps.Audit.Progress.WithTx(ctx, fn)
}

// legacyUnlockTransaction reads its snapshot before it writes, on purpose:
// the unlock's compare on the lock row rejects a stale unlock, and a commit by
// another writer in between is reported as a conflict rather than waited out.
func (s *TaskService) legacyUnlockTransaction(ctx context.Context, fn func(storage.Store) error) error {
	if s.inTransaction != nil {
		return fn(s.inTransaction)
	}
	return storage.OptimisticTx(ctx, s.deps.Audit.Progress, fn)
}

// Policy binding is shared by provider admission and required-audit commands.
// General InTransaction callers retain their existing collaborators.
func (s *TaskService) bindAdmittedPolicies() *TaskService {
	bound := *s
	if s.updatePolicyFactory != nil {
		bound.precondEval = s.updatePolicyFactory(s.inTransaction)
	}
	if lookup, ok := s.workflowDefinitions.(interface {
		InTransaction(storage.Store) ProcessDefinitionLookup
	}); ok {
		bound.workflowDefinitions = lookup.InTransaction(s.inTransaction)
	}
	return &bound
}

// requiredAuditTransaction is deliberately opt-in: ordinary InTransaction callers
// retain their existing evaluator and error behavior.
func (s *TaskService) requiredAuditTransaction() (*TaskService, error) {
	if s.inTransaction == nil {
		return nil, fmt.Errorf("required_audit_transaction_required: %w", model.ErrInvalid)
	}
	if s.deps.Audit.StatusLog == nil {
		return nil, fmt.Errorf("required_audit_store_required: %w", model.ErrInvalid)
	}
	if s.precondEval != nil && s.updatePolicyFactory == nil {
		return nil, fmt.Errorf("required_audit_policy_factory_required: %w", model.ErrServiceUnavailable)
	}
	if s.workflowDefinitions != nil {
		if _, ok := s.workflowDefinitions.(interface {
			InTransaction(storage.Store) ProcessDefinitionLookup
		}); !ok {
			return nil, fmt.Errorf("required_audit_definition_binding_required: %w", model.ErrServiceUnavailable)
		}
	}
	bound := s.bindAdmittedPolicies()
	if s.precondEval != nil && bound.precondEval == nil {
		return nil, fmt.Errorf("required_audit_policy_factory_required: %w", model.ErrServiceUnavailable)
	}
	if s.workflowDefinitions != nil && bound.workflowDefinitions == nil {
		return nil, fmt.Errorf("required_audit_definition_binding_required: %w", model.ErrServiceUnavailable)
	}
	return bound, nil
}

// InTransaction keeps workflow resolution rooted at the same project while
// replacing the project reader, without copying a mutex or shared cache.
func (l *WorkflowProcessDefinitionLookup) InTransaction(store storage.Store) ProcessDefinitionLookup {
	if l == nil {
		return nil
	}
	return l.rebind(store)
}
func (l *WorkflowProcessDefinitionLookup) rebind(store storage.Store) *WorkflowProcessDefinitionLookup {
	if l == nil {
		return nil
	}
	bound := NewWorkflowProcessDefinitionLookup(store, l.projectRoot)
	bound.providerErr = l.providerErr
	return bound
}
