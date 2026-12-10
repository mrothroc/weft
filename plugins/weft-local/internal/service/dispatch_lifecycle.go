package service

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type dispatchLifecycleService struct {
	store storage.Store
	tasks *TaskService
}

// NewDispatchLifecycleBackend binds task policy to the storage transaction owner.
// Guarded acceptance and lifecycle effects share the same storage owner.
func (s *TaskService) NewDispatchLifecycleBackend(store storage.Store) daemonproto.DispatchLifecycleBackend {
	return &dispatchLifecycleService{store: store, tasks: s}
}
func (s *dispatchLifecycleService) Contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	unavailable := func() (daemonproto.DispatchLifecycleContractResult, error) {
		return daemonproto.DispatchLifecycleContractResult{}, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "guarded dispatch storage is required", daemonproto.ErrorKindLifecycleRequired)
	}
	port, ok := s.store.(storage.DispatchAdmissionStore)
	if !ok {
		return unavailable()
	}
	if _, ok = s.store.(storage.DispatchLifecycleStore); !ok {
		return unavailable()
	}
	if _, ok = s.store.(storage.DispatchSessionReservationStore); !ok {
		return unavailable()
	}
	if _, ok = s.store.(storage.DispatchSessionExecutionValidator); !ok {
		return unavailable()
	}
	result, err := port.DispatchAcceptanceContract(ctx)
	if err != nil {
		return unavailable()
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return unavailable()
	}
	result, err = daemonproto.DecodeDispatchLifecycleContractResult(raw)
	if err != nil {
		return unavailable()
	}
	return result, nil
}

func (s *dispatchLifecycleService) port() (storage.DispatchLifecycleStore, error) {
	p, ok := s.store.(storage.DispatchLifecycleStore)
	if !ok {
		return nil, &storage.UnsupportedCapabilityError{Capability: "dispatch_lifecycle"}
	}
	return p, nil
}
func (s *dispatchLifecycleService) Open(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error) {
	port, err := s.port()
	if err != nil {
		return daemonproto.DispatchLifecycleOpenResult{}, err
	}
	result, err := port.OpenDispatchLifecycle(ctx, p)
	return result, dispatchLifecycleServiceError(err)
}
func (s *dispatchLifecycleService) Read(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error) {
	port, err := s.port()
	if err != nil {
		return daemonproto.DispatchLifecycleReadResult{}, err
	}
	result, err := port.ReadDispatchLifecycle(ctx, p)
	return result, dispatchLifecycleServiceError(err)
}
func (s *dispatchLifecycleService) Reserve(ctx context.Context, p daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	port, ok := s.store.(storage.DispatchSessionReservationStore)
	if !ok {
		return daemonproto.WorkSessionReserveResult{}, &storage.UnsupportedCapabilityError{Capability: "dispatch_session_reservation"}
	}
	result, err := port.ReserveDispatchSession(ctx, p)
	return result, dispatchLifecycleServiceError(err)
}
func (s *dispatchLifecycleService) Release(ctx context.Context, p daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	port, ok := s.store.(storage.DispatchSessionReservationStore)
	if !ok {
		return daemonproto.WorkSessionReleaseResult{}, &storage.UnsupportedCapabilityError{Capability: "dispatch_session_reservation"}
	}
	result, err := port.ReleaseDispatchSession(ctx, p)
	return result, dispatchLifecycleServiceError(err)
}
func (s *dispatchLifecycleService) Apply(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) (daemonproto.DispatchLifecycleApplyResult, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return daemonproto.DispatchLifecycleApplyResult{}, err
	}
	if _, err = daemonproto.DecodeDispatchLifecycleApplyParams(raw); err != nil {
		return daemonproto.DispatchLifecycleApplyResult{}, err
	}
	port, err := s.port()
	if err != nil {
		return daemonproto.DispatchLifecycleApplyResult{}, err
	}
	result, err := port.ApplyDispatchLifecycle(ctx, p, func(tx storage.Store) error {
		task, err := tx.GetTask(ctx, p.Binding.TaskID)
		if err != nil {
			return err
		}
		bound := s.tasks.InTransaction(tx)
		switch p.Command.Kind {
		case "reopen":
			_, err = bound.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: *p.Command.Reason, Force: true, ClaimedBy: *p.Command.Actor, ChangedBy: *p.Command.Actor, ExpectedUpdatedAt: &task.UpdatedAt, RequireAudit: true})
		case "restore":
			// The legacy clear-claim entry point has best-effort audit semantics.
			// Suppress that audit and require the shared audit writer in this same
			// transaction, so an audit failure cannot mint a successful receipt.
			var restored *model.Task
			restored, err = bound.TransitionTaskAndClearClaim(ctx, task.ID, TaskClearClaimCommand{Status: model.TaskStatusEscalated, Reason: *p.Command.Reason, Force: true, ChangedBy: *p.Command.Actor, ExpectedUpdatedAt: &task.UpdatedAt, SkipAudit: true})
			if err == nil {
				policy := transitionPolicy(true, *p.Command.Actor, false, nil)
				policy.requireAudit = true
				err = bound.recordTransitionAudit(ctx, task.ID, task.Status, restored.Status, restored.UpdatedAt, policy, *p.Command.Reason)
			}
		default:
			return model.ErrInvalid
		}
		return err
	})
	return result, dispatchLifecycleServiceError(err)
}

// Promote only closed storage classifiers; never wrap arbitrary error text into
// a protocol diagnostic containing a runtime bearer or untrusted payload path.
func dispatchLifecycleServiceError(err error) error {
	if err == nil {
		return nil
	}
	var reason interface{ Reason() string }
	if errors.As(err, &reason) {
		switch kind := reason.Reason(); kind {
		case daemonproto.ErrorKindLifecycleNamespace, daemonproto.ErrorKindLifecycleConflict, daemonproto.ErrorKindSessionOwnership, daemonproto.ErrorKindSessionReserved:
			return errors.Join(daemonproto.ErrorWithKind("CONFLICT", "dispatch lifecycle request refused", kind), model.ErrConflict)
		}
	}
	return err
}
