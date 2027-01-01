package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

func (s *Service) withProviderEpoch(ctx context.Context, r admissionstore.Record, q TaskEnqueuer, fn func(daemonproto.DispatchLifecycleBackend, daemonproto.DispatchLifecycleReadParams, admissionstore.Submission) error) error {
	return s.withOccurrenceEffectRetry(ctx, r, func() error {
		if err := s.checkAdmissionBinding(); err != nil {
			return err
		}
		state, err := s.journal().ReadSubmission(ctx, r)
		if err != nil {
			return err
		}
		if state.RefusalDigest != "" {
			return ErrAdmissionRejected
		}
		if state.Provider == nil || state.RecoveryID != "" || state.Generation != r.ObservedRecoveryGeneration {
			return ErrOccurrenceNeedsRecovery
		}
		if state.Outcome == "accepted" {
			return fn(nil, daemonproto.DispatchLifecycleReadParams{}, state)
		}
		backend, epoch, state, err := s.openProviderEpoch(ctx, r, q, state)
		if err != nil {
			return err
		}
		return fn(backend, epoch, state)
	})
}

// Only an actual complete read can establish negative effect evidence. An apply
// reply or a host task-status observation must never manufacture such a snapshot.
func (s *Service) readProvider(ctx context.Context, r admissionstore.Record, b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams) (admissionstore.Submission, error) {
	result, err := b.Read(ctx, e)
	if err != nil {
		return admissionstore.Submission{}, SafeLifecycleDiagnostic(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return admissionstore.Submission{}, SafeLifecycleDiagnostic(err)
	}
	return s.journal().SettleProviderSnapshot(ctx, r, e, raw)
}
func (s *Service) applyProvider(ctx context.Context, r admissionstore.Record, b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, command daemonproto.DispatchLifecycleCommand) (admissionstore.Submission, error) {
	params, err := s.journal().GrantProviderEffect(ctx, r, e, command)
	if err != nil {
		return admissionstore.Submission{}, err
	}
	if _, err = b.Apply(ctx, params); err != nil {
		return admissionstore.Submission{}, fmt.Errorf("dispatch lifecycle %s unavailable: %w", command.Kind, SafeLifecycleDiagnostic(err))
	}
	return s.readProvider(ctx, r, b, e)
}
func providerCommand(r admissionstore.Record, state admissionstore.Submission, kind string) (daemonproto.DispatchLifecycleCommand, error) {
	if effect, ok := state.Effects[kind]; ok {
		var command daemonproto.DispatchLifecycleCommand
		if err := json.Unmarshal(effect.Command, &command); err != nil {
			return command, admissionstore.ErrConflict
		}
		if command.Kind != kind {
			return command, admissionstore.ErrConflict
		}
		return command, nil
	}
	command := daemonproto.DispatchLifecycleCommand{Kind: kind}
	if kind == "reopen" || kind == "restore" {
		actor := hostproto.RedispatchClaimant
		reason := "daemon redispatch rejected; restored escalated status"
		if kind == "reopen" {
			var frozen redispatchAdmissionSnapshot
			if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
				return command, err
			}
			reason = fmt.Sprintf("daemon redispatch with model %s", frozen.Outcome.Model)
		}
		command.Actor, command.Reason = &actor, &reason
	}
	return command, nil
}
func (s *Service) compensateProvider(ctx context.Context, r admissionstore.Record, q TaskEnqueuer, b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, state admissionstore.Submission) error {
	if state.Compensated() {
		if r.Kind == "scheduler" {
			return s.retireRejectedScheduler(ctx, r, q, b, e)
		}
		return nil
	}
	if !state.Sealed || state.Outcome != "rejected" {
		return nil
	}
	for _, kind := range []string{"seal_rejected", "restore", "abandon"} {
		if state.Effects[kind].State == "ack" {
			continue
		}
		if kind == "restore" && state.Effects["reopen"].State != "ack" {
			continue
		}
		command, err := providerCommand(r, state, kind)
		if err != nil {
			return err
		}
		state, err = s.applyProvider(ctx, r, b, e, command)
		if err != nil {
			return err
		}
	}
	if r.Kind == "scheduler" {
		return s.retireRejectedScheduler(ctx, r, q, b, e)
	}
	return nil
}
func (s *Service) compensateRecordedProvider(ctx context.Context, r admissionstore.Record, q TaskEnqueuer) error {
	cleanup, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	return s.withProviderEpoch(cleanup, r, q, func(b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, state admissionstore.Submission) error {
		return s.compensateProvider(cleanup, r, q, b, e, state)
	})
}
func (s *Service) finalizeProvider(ctx context.Context, r admissionstore.Record, q TaskEnqueuer) {
	cleanup, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	if err := s.checkAdmissionBinding(); err != nil {
		return
	}
	if _, err := s.journal().VetoUnusedProvider(cleanup, r); err != nil {
		return
	}
	_ = s.withProviderEpoch(cleanup, r, q, func(b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, state admissionstore.Submission) error {
		if state.Outcome == "accepted" || state.Compensated() {
			return nil
		}
		if !state.Sealed {
			sealed, err := s.journal().SealGuardedUnused(cleanup, r, e)
			if err != nil || !sealed {
				return err
			}
			state, err = s.journal().ReadSubmission(cleanup, r)
			if err != nil {
				return err
			}
		}
		return s.compensateProvider(cleanup, r, q, b, e, state)
	})
}

func (s *Service) rejectUnusedProviderSubmission(ctx context.Context, r admissionstore.Record, q TaskEnqueuer, b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, cause error) (SubmissionDisposition, error) {
	cleanup, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	sealed, err := s.journal().SealGuardedUnused(cleanup, r, e)
	if err != nil {
		return SubmissionUnknown, err
	}
	if !sealed {
		return SubmissionUnknown, ErrOccurrenceNeedsRecovery
	}
	state, err := s.journal().ReadSubmission(cleanup, r)
	if err != nil {
		return SubmissionUnknown, err
	}
	return SubmissionRejected, errors.Join(cause, ErrAdmissionRejected, s.compensateProvider(cleanup, r, q, b, e, state))
}

func (s *Service) submitProvider(ctx context.Context, r admissionstore.Record, request EnqueueRequest, q TaskEnqueuer, storedTask, checkExistence bool) (disposition SubmissionDisposition, frozen EnqueueRequest, err error) {
	disposition, frozen = SubmissionUnknown, request
	err = s.withProviderEpoch(ctx, r, q, func(b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, state admissionstore.Submission) error {
		if state.Outcome == "accepted" {
			disposition = SubmissionAccepted
			return json.Unmarshal(state.Request, &frozen)
		}
		if state.Sealed {
			disposition = SubmissionRejected
			return errors.Join(ErrAdmissionRejected, s.compensateProvider(ctx, r, q, b, e, state))
		}
		// Existing receipts can settle above. A legacy flat stored-task
		// snapshot cannot start another queue invocation.
		if storedTask && request.Workflow == nil {
			return ErrOccurrenceNeedsRecovery
		}
		if checkExistence && state.Mode == "" && s.deps.Hydration != nil && s.deps.Hydration.Lifecycle != nil {
			lifecycle := s.deps.Hydration.Lifecycle
			task, err := lifecycle.Get(ctx, request.TaskID)
			if err != nil {
				return err
			}
			if task == nil {
				disposition, err = s.rejectUnusedProviderSubmission(ctx, r, q, b, e, fmt.Errorf("task %s not found", request.TaskID))
				return err
			}
			if r.Kind == "enqueue" && s.deps.WorkflowStartStateResolver != nil {
				_, err := retryWorkflowStartState(ctx, s.deps.WorkflowStartStateResolver, WorkflowStartStateRequest{
					Scheduler: SchedulerSelectionFromContext(ctx),
					TaskID:    request.TaskID,
					Status:    &task.Status,
				})
				if err != nil {
					if outcome, _ := ClassifyWorkflowStartStateError(err); outcome == WorkflowStartDeclined {
						disposition, err = s.rejectUnusedProviderSubmission(ctx, r, q, b, e, fmt.Errorf("workflow entry declined for task %s (status: %s)", request.TaskID, task.Status))
					}
					return err
				}
			}
			if r.Kind == "redispatch" && state.Effects["reopen"].State != "ack" && task.Status != lifecycle.EscalatedState() {
				disposition, err = s.rejectUnusedProviderSubmission(ctx, r, q, b, e, fmt.Errorf("task %s is not escalated (status: %s)", request.TaskID, task.Status))
				return err
			}
		}
		local := false
		if r.Kind == "enqueue" || r.Kind == "scheduler" {
			var snap enqueueAdmissionSnapshot
			if err := json.Unmarshal(r.FrozenRequest, &snap); err != nil {
				return err
			}
			local = snap.Outcome.Queue == "local"
		} else {
			var snap redispatchAdmissionSnapshot
			if err := json.Unmarshal(r.FrozenRequest, &snap); err != nil {
				return err
			}
			local = snap.Outcome.Queue == "local"
		}
		if local {
			if _, err := ResolveRegistryEngine(s.deps.Registry, request.RequiredEngine, ""); err != nil {
				return err
			}
		}
		if r.Kind == "redispatch" && state.Effects["reopen"].State != "ack" {
			command, err := providerCommand(r, state, "reopen")
			if err != nil {
				return err
			}
			state, err = s.applyProvider(ctx, r, b, e, command)
			if err != nil {
				return err
			}
		}
		if r.Kind == "scheduler" {
			if err := s.transferScheduler(ctx, r, q, b, e); err != nil {
				return err
			}
		}
		invocation, params, err := s.journal().BeginGuardedSubmission(ctx, r, e, hostproto.PoolAdmissionDedupContract, e.ExpectedProviderNamespace, s.admissionNow(), func(run executor.RunAdmission) ([]byte, error) {
			copy := request
			copy.Run = run
			return json.Marshal(copy)
		})
		if err != nil {
			return err
		}
		if err = json.Unmarshal(invocation.Request, &frozen); err != nil {
			return err
		}
		frozen.ExpectedDedupNamespaceID = invocation.Namespace
		port, ok := q.(GuardedProvider)
		if !ok {
			return NewProviderLifecycleUnavailable("selected daemon provider", "guarded provider", nil)
		}
		_, submitErr := port.SubmitGuarded(ctx, params)
		observed := ClassifySubmission(submitErr)
		diagnostic := safeLifecycleDiagnostic(submitErr, errors.Is(submitErr, context.DeadlineExceeded) && preparationDeadlineExpired(ctx))
		cleanup, cancel := DetachedCleanupContext(ctx)
		defer cancel()
		if observed == SubmissionAccepted {
			disposition = SubmissionAccepted
			// A complete read settles immutable acceptance separately from historical
			// invocation observations. An uncertain result is read on the next retry.
			if _, err = s.readProvider(cleanup, r, b, e); err != nil {
				return fmt.Errorf("accepted; journal settlement pending: %w", err)
			}
		}
		settled, err := s.journal().FinishGuardedSubmission(cleanup, r, e, invocation.Token, string(observed))
		if err != nil {
			if observed == SubmissionRejected && errors.Is(err, admissionstore.ErrConflict) {
				return errors.Join(diagnostic, err, fmt.Errorf("%w: scope=%q key=%q run_id=%q", admissionstore.ErrAdmissionRetirementMismatch, r.Scope, r.Key, r.Run.RunID))
			}
			return errors.Join(diagnostic, err)
		}
		switch settled.Outcome {
		case "accepted":
			disposition = SubmissionAccepted
			return nil
		case "rejected":
			disposition = SubmissionRejected
			return errors.Join(ErrAdmissionRejected, diagnostic, s.compensateProvider(cleanup, r, q, b, e, settled))
		default:
			return &SubmissionError{Disposition: SubmissionUnknown, Cause: diagnostic}
		}
	})
	return disposition, frozen, err
}

func (s *Service) expiredProviderSubmission(ctx context.Context, r admissionstore.Record, request EnqueueRequest, q TaskEnqueuer, cause error) (SubmissionDisposition, EnqueueRequest, error) {
	disposition := SubmissionUnknown
	err := s.withProviderEpoch(ctx, r, q, func(b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams, state admissionstore.Submission) error {
		if state.Outcome == "accepted" {
			disposition = SubmissionAccepted
			return json.Unmarshal(state.Request, &request)
		}
		if !state.Sealed {
			sealed, err := s.journal().SealGuardedUnused(ctx, r, e)
			if err != nil || !sealed {
				return err
			}
			state, err = s.journal().ReadSubmission(ctx, r)
			if err != nil {
				return err
			}
		}
		disposition = SubmissionRejected
		return s.compensateProvider(ctx, r, q, b, e, state)
	})
	return disposition, request, errors.Join(cause, err)
}

// openProviderEpoch runs under the caller's existing effect lock, including
// accepted settlement. It never submits another queue invocation.
func (s *Service) openProviderEpoch(ctx context.Context, r admissionstore.Record, q TaskEnqueuer, state admissionstore.Submission) (daemonproto.DispatchLifecycleBackend, daemonproto.DispatchLifecycleReadParams, admissionstore.Submission, error) {
	var empty daemonproto.DispatchLifecycleReadParams
	backend, err := poolBackend(ctx, q)
	if err != nil {
		return nil, empty, state, retainedLifecycleRefusal(err, r)
	}
	contract, err := backend.Contract(ctx)
	if err != nil {
		return nil, empty, state, retainedLifecycleRefusal(NewProviderLifecycleUnavailable("selected daemon provider", "lifecycle contract", err), r)
	}
	if contract.ProviderNamespace != state.Provider.Namespace {
		return nil, empty, state, errors.Join(dispatcherrors.ErrNamespace, daemonproto.ErrorWithKind("CONFLICT", daemonproto.ErrorKindLifecycleNamespace, daemonproto.ErrorKindLifecycleNamespace))
	}
	dedup, ok := q.(SubmissionDedupProvider)
	if !ok {
		return nil, empty, state, retainedLifecycleRefusal(NewProviderLifecycleUnavailable("selected daemon provider", "dedup contract", nil), r)
	}
	att, err := dedup.SubmissionDedupContract(ctx)
	if err != nil {
		return nil, empty, state, err
	}
	if att.Contract != hostproto.PoolAdmissionDedupContract {
		return nil, empty, state, admissionstore.ErrDedupRequired
	}
	if att.NamespaceID != state.Provider.Namespace {
		return nil, empty, state, errors.Join(dispatcherrors.ErrNamespace, daemonproto.ErrorWithKind("CONFLICT", daemonproto.ErrorKindLifecycleNamespace, daemonproto.ErrorKindLifecycleNamespace))
	}
	intent, err := s.journal().BeginProviderEpoch(ctx, r)
	if err != nil {
		return nil, empty, state, err
	}
	opened, err := backend.Open(ctx, intent)
	if err != nil {
		return nil, empty, state, SafeLifecycleDiagnostic(err)
	}
	raw, err := json.Marshal(opened)
	if err != nil {
		return nil, empty, state, SafeLifecycleDiagnostic(err)
	}
	epoch, err := s.journal().RecordProviderHandle(ctx, r, intent, raw)
	if err != nil {
		return nil, empty, state, err
	}
	state, err = s.readProvider(ctx, r, backend, epoch)
	if err != nil {
		return nil, empty, state, err
	}
	return backend, epoch, state, nil
}
