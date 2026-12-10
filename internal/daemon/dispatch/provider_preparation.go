package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

func poolBackend(ctx context.Context, q TaskEnqueuer) (daemonproto.DispatchLifecycleBackend, error) {
	p, ok := q.(GuardedProvider)
	if !ok {
		return nil, NewProviderLifecycleUnavailable("selected daemon provider", "guarded provider", nil)
	}
	return p.LifecycleBackend(ctx)
}

func (s *Service) releasePreparation(ctx context.Context, backend daemonproto.DispatchLifecycleBackend, id string) error {
	params, phase, err := s.journal().PreparationRelease(ctx, id)
	if errors.Is(err, admissionstore.ErrPreparationUnreserved) {
		// Nothing was reserved on record: leave the intent for recovery, which
		// replays it, and keep the caller's own failure as the reported error.
		return s.journal().RequestPreparationRelease(ctx, id, s.admissionNow())
	}
	if err != nil {
		if phase == "intent" {
			return errors.Join(err, s.journal().RequestPreparationRelease(ctx, id, s.admissionNow()))
		}
		return err
	}
	if phase == "published" || phase == "released" {
		return nil
	}
	if err = s.journal().RequestPreparationRelease(ctx, id, s.admissionNow()); err != nil {
		return err
	}
	result, err := backend.Release(ctx, params)
	if err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	return s.journal().RecordPreparationRelease(ctx, id, raw, s.admissionNow())
}

type poolPreparationOptions struct {
	push        bool
	explicitKey bool
	createTask  func() (string, error)
}

// withPoolPreparation holds the existing process-owned lock through the full
// prepare/publish interval. A crash successor replays and releases original
// unpublished ownership before creating a new preparation identity.
func withPoolPreparation[T any](s *Service, ctx context.Context, c admissionstore.Candidate, q TaskEnqueuer, begin WorkSessionBegin, prepare func(string, string) (T, error), options ...poolPreparationOptions) (out T, err error) {
	backend, err := poolBackend(ctx, q)
	if err != nil {
		return out, err
	}
	contract, err := backend.Contract(ctx)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	if begin.Metadata["settlement_contract"] != "" && begin.Metadata["settlement_namespace"] != contract.ProviderNamespace {
		return out, dispatcherrors.ErrNamespace
	}
	var opts poolPreparationOptions
	if len(options) > 0 {
		opts = options[0]
	}
	// A v1 result has no mode advertisement. Remove that rollout case with
	// "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
	if opts.push && !slices.Contains(contract.GuardedDispatchModes, daemonproto.DispatchModePush) {
		pending, err := s.journal().MatchingUnfinishedPreparations(ctx, c, opts.explicitKey, begin.TaskID, begin.RepoRoot)
		if err != nil {
			return out, err
		}
		if err = s.recoverPoolPreparations(ctx, q, backend, pending); err != nil {
			return out, err
		}
		return out, unsupportedGuardedPush(q, contract.GuardedDispatchModes)
	}
	if opts.createTask != nil {
		if err = ctx.Err(); err != nil {
			return out, err
		}
		if begin.TaskID, err = opts.createTask(); err != nil {
			return out, err
		}
		if err = ctx.Err(); err != nil {
			return out, err
		}
	}
	if c.Kind == "enqueue" {
		err := checkPoolAdmission(ctx, q, daemonproto.PoolAdmissionCheckParams{
			Version: 1, Placement: "pool", TaskID: begin.TaskID, AdmissionKey: c.Key,
			ExpectedProviderNamespace: contract.ProviderNamespace,
		})
		if err != nil {
			return out, err
		}
	}
	pending, err := s.journal().UnfinishedPreparations(ctx, c.Scope, c.Kind, c.Key, begin.TaskID, begin.RepoRoot)
	if err != nil {
		return out, err
	}
	if err = s.recoverPoolPreparations(ctx, q, backend, pending); err != nil {
		return out, err
	}
	params := daemonproto.SchedulerDispatchPreparation{Version: 1, PreparationID: uuid.NewString(), ExpectedProviderNamespace: contract.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: begin.TaskID, RepoRoot: begin.RepoRoot, AgentID: begin.AgentID, ExecutionSource: c.Kind, ReleaseID: begin.ReleaseID, Metadata: begin.Metadata}}
	if c.Kind == "scheduler" {
		selection, ok := schedulerSelection(ctx)
		if !ok {
			return out, daemonproto.LifecycleInvalid("scheduler_selection")
		}
		params.Scheduler = &selection
		params.Begin.ExecutionSource = "enqueue"
	}
	if params.Begin.Metadata == nil {
		params.Begin.Metadata = map[string]string{}
	}
	var raw json.RawMessage
	if params.Scheduler != nil {
		raw, err = json.Marshal(params)
	} else {
		raw, err = json.Marshal(params.Reservation())
	}
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	if err = s.journal().PrepareSession(ctx, c.Scope, c.Kind, c.Key, c.Digest, raw, s.admissionNow()); err != nil {
		return out, err
	}
	err = s.journal().WithPreparationLock(ctx, params.PreparationID, func() (err error) {
		var unrecordedGrant json.RawMessage
		defer func() {
			if err == nil {
				return
			}
			cleanup, cancel := DetachedCleanupContext(ctx)
			defer cancel()
			// Cancellation can interrupt the journal write after reserve was
			// acknowledged. Record that exact grant before asking for release.
			if unrecordedGrant != nil {
				if recordErr := s.journal().RecordReservation(cleanup, params.PreparationID, unrecordedGrant, s.admissionNow()); recordErr != nil {
					err = errors.Join(err, recordErr)
					return
				}
			}
			err = errors.Join(err, s.releasePreparation(cleanup, backend, params.PreparationID))
		}()
		grant, err := reservePreparation(ctx, q, backend, params)
		if err != nil {
			return SafeLifecycleDiagnostic(err)
		}
		encoded, err := json.Marshal(grant)
		if err != nil {
			return SafeLifecycleDiagnostic(err)
		}
		if err = s.journal().RecordReservation(ctx, params.PreparationID, encoded, s.admissionNow()); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				unrecordedGrant = encoded
			}
			return err
		}
		if grant.State != "reserved" {
			return admissionstore.ErrRecovery
		}
		out, err = prepare(grant.SessionID, params.PreparationID)
		return err
	})
	return out, err
}

func (s *Service) recoverPoolPreparations(ctx context.Context, q TaskEnqueuer, backend daemonproto.DispatchLifecycleBackend, pending []daemonproto.SchedulerDispatchPreparation) error {
	for _, original := range pending {
		err := s.journal().WithPreparationLock(ctx, original.PreparationID, func() error {
			grant, err := reservePreparation(ctx, q, backend, original)
			if err != nil {
				return SafeLifecycleDiagnostic(err)
			}
			raw, err := json.Marshal(grant)
			if err != nil {
				return SafeLifecycleDiagnostic(err)
			}
			if err = s.journal().RecordReservation(ctx, original.PreparationID, raw, s.admissionNow()); err != nil {
				return err
			}
			cleanup, cancel := DetachedCleanupContext(ctx)
			defer cancel()
			return s.releasePreparation(cleanup, backend, original.PreparationID)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func reservePreparation(ctx context.Context, q TaskEnqueuer, backend daemonproto.DispatchLifecycleBackend, p daemonproto.SchedulerDispatchPreparation) (daemonproto.WorkSessionReserveResult, error) {
	if p.Scheduler == nil {
		return backend.Reserve(ctx, p.Reservation())
	}
	transferer, ok := q.(SchedulerDispatchTransferer)
	if !ok {
		return daemonproto.WorkSessionReserveResult{}, NewProviderLifecycleUnavailable("selected daemon provider", "scheduler preparation", nil)
	}
	request := daemonproto.SchedulerDispatchTransferParams{Version: 1, Preparation: &p}
	raw, err := json.Marshal(request)
	if err != nil {
		return daemonproto.WorkSessionReserveResult{}, err
	}
	request, err = daemonproto.DecodeSchedulerDispatchTransferParams(raw)
	if err != nil {
		return daemonproto.WorkSessionReserveResult{}, err
	}
	result, err := transferer.TransferSchedulerDispatch(ctx, request)
	if err != nil {
		return daemonproto.WorkSessionReserveResult{}, err
	}
	raw, err = json.Marshal(result)
	if err != nil {
		return daemonproto.WorkSessionReserveResult{}, err
	}
	result, err = daemonproto.DecodeSchedulerDispatchTransferResult(raw)
	if err != nil {
		return daemonproto.WorkSessionReserveResult{}, err
	}
	if result.Preparation == nil || result.Preparation.PreparationID != p.PreparationID || result.Preparation.ProviderNamespace != p.ExpectedProviderNamespace {
		return daemonproto.WorkSessionReserveResult{}, daemonproto.LifecycleInvalid("scheduler_preparation_reply")
	}
	return *result.Preparation, nil
}
