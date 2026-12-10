package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

var ErrSchedulerRecoveryPending = errors.New("scheduler recovery is incomplete; retained reservation must be reconciled before selection")

// ReconcileScheduler uses one budget for discovery, provider due recovery and
// journal settlement. A failed/incomplete pass cannot lend selection authority.
func (s *Service) ReconcileScheduler(ctx context.Context, b SchedulerBackend, contract daemonproto.SchedulerDispatchContractResult) (next *time.Time, err error) {
	source := execproc.TimeoutSourceFromContext(ctx, "dispatch-reconcile")
	ctx, cancel := controlledTimeout(ctx, dispatchCleanupGrace, source, s.reconcileTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	ctx = context.WithValue(ctx, schedulerRecoveryDeadlineKey{}, deadline)
	var recovering *admissionstore.SchedulerCapacityRecord
	var pending error
	busy := map[string]bool{}
	var unlocks []func() error
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			err = errors.Join(err, unlocks[i]())
		}
	}()
	defer func() {
		err = errors.Join(err, pending)
		err = schedulerRecoveryFailure(daemonproto.MethodSchedulerDispatchReconcile, contract.ProviderNamespace, s.deps.ProjectRoot, recovering, err)
	}()
	slots, err := s.journal().OutstandingSchedulerCapacity(ctx, s.deps.ProjectRoot)
	if err != nil {
		return nil, err
	}
	q, _, err := s.selectTaskEnqueuer("")
	if err != nil {
		return nil, err
	}
	for _, slot := range slots {
		recovering = &slot
		if slot.Request.ProviderNamespace != contract.ProviderNamespace {
			return nil, dispatcherrors.ErrNamespace
		}
		unlock, lockErr := s.journal().LockSchedulerSubmission(ctx, slot.Request.ReservationID)
		if errors.Is(lockErr, admissionstore.ErrPreparationBusy) {
			busy[slot.Request.ReservationID] = true
			preparationID := ""
			if slot.RunID != "" {
				record, readErr := s.journal().SchedulerAdmission(ctx, slot)
				if readErr == nil {
					state, e := s.journal().ReadSubmission(ctx, record)
					readErr = e
					if e == nil && state.Provider != nil {
						preparationID = state.Provider.Binding.PreparationID
					}
				}
				pending = errors.Join(pending, readErr)
			}
			pending = errors.Join(pending, schedulerPreparationBusy(slot, preparationID, lockErr))
			continue
		}
		if lockErr != nil {
			return nil, lockErr
		}
		unlocks = append(unlocks, unlock)

		if slot.RunID == "" {
			if err = s.releaseSchedulerPreparations(ctx, q, slot); err != nil {
				var progress *SchedulerPreparationInProgressError
				if !errors.As(err, &progress) {
					return nil, errors.Join(ErrSchedulerRecoveryPending, err)
				}
				busy[slot.Request.ReservationID] = true
				pending = errors.Join(pending, err)
			}
		} else {
			record, e := s.journal().SchedulerAdmission(ctx, slot)
			if e != nil {
				return nil, e
			}
			state, e := s.journal().ReadSubmission(ctx, record)
			if e != nil {
				return nil, e
			}
			if state.Outcome != "accepted" && !state.Compensated() && state.Mode == "" {
				request := slot.Request
				request.Action = "resolve"
				resolved, e := schedulerCall(ctx, daemonproto.MethodSchedulerLease, request, b.AcquireSchedulerLease)
				if e != nil {
					return nil, e
				}
				if resolved.GrantState == "expired" || resolved.GrantState == "recovery" || resolved.GrantState == "released" {
					// No queue invocation was ever granted. Seal the candidate
					// under provider authority before recovering its old source;
					// delayed transfer cannot revive this unused candidate.
					s.finalizeProvider(ctx, record, q)
					state, e = s.journal().ReadSubmission(ctx, record)
					if e != nil {
						return nil, e
					}
					if !state.Compensated() {
						return nil, ErrSchedulerRecoveryPending
					}
				}
			}
			if state.Outcome != "accepted" && !state.Compensated() {
				prepared, e := s.replayEnqueue(ctx, record, q, true)
				if e != nil {
					return nil, e
				}
				if source != nil {
					prepared.setPreparation(&preparationBudget{caller: ctx, ctx: ctx, cancel: func() {}, controlled: true})
				}
				_, submitErr := prepared.Submit(ctx)
				prepared.FinalizeSession(ctx)
				state, e = s.journal().ReadSubmission(ctx, record)
				if e != nil {
					return nil, e
				}
				if state.Outcome != "accepted" && !state.Compensated() {
					return nil, errors.Join(ErrSchedulerRecoveryPending, submitErr)
				}
			}
		}
	}
	recovering = nil
	observations := map[string]daemonproto.SchedulerDispatchObservation{}
	cursor := ""
	for {
		p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: contract.ProviderNamespace, RepoRoot: s.deps.ProjectRoot, Cursor: cursor, Limit: 100}
		result, e := schedulerCall(ctx, daemonproto.MethodSchedulerDispatchReconcile, p, b.ReconcileSchedulerDispatch)
		if e != nil {
			return nil, errors.Join(ErrSchedulerRecoveryPending, e)
		}
		for _, observation := range result.Observations {
			id := observation.Identity.Run.RunID
			if _, duplicate := observations[id]; duplicate {
				return nil, ErrSchedulerRecoveryPending
			}
			observations[id] = observation
		}
		if result.NextDue != nil && (next == nil || result.NextDue.Before(*next)) {
			value := *result.NextDue
			next = &value
		}
		if result.Complete {
			break
		}
		if result.Cursor == cursor {
			return nil, ErrSchedulerRecoveryPending
		}
		cursor = result.Cursor
	}
	// Settled history is absent from ordinary provider discovery. Only the
	// journal's bounded outstanding set needs exact terminal evidence on replay.
	for _, slot := range slots {
		if slot.RunID == "" || busy[slot.Request.ReservationID] {
			continue
		}
		if _, found := observations[slot.RunID]; found {
			continue
		}
		p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: contract.ProviderNamespace, RepoRoot: s.deps.ProjectRoot, RunID: slot.RunID, Limit: 1}
		result, e := schedulerCall(ctx, daemonproto.MethodSchedulerDispatchReconcile, p, b.ReconcileSchedulerDispatch)
		if e != nil {
			return nil, errors.Join(ErrSchedulerRecoveryPending, e)
		}
		if !result.Complete {
			return nil, ErrSchedulerRecoveryPending
		}
		for _, observation := range result.Observations {
			observations[observation.Identity.Run.RunID] = observation
		}
	}
	for _, slot := range slots {
		if busy[slot.Request.ReservationID] {
			continue
		}
		recovering = &slot
		if err = ctx.Err(); err != nil {
			return nil, errors.Join(ErrSchedulerRecoveryPending, err)
		}
		slot, err = s.journal().ReadSchedulerCapacity(ctx, slot.Request.ReservationID)
		if err != nil {
			return nil, err
		}
		if slot.RetiredAt != nil {
			continue
		}
		if slot.RunID != "" {
			record, e := s.journal().SchedulerAdmission(ctx, slot)
			if e != nil {
				return nil, e
			}
			state, e := s.journal().ReadSubmission(ctx, record)
			if e != nil {
				return nil, e
			}
			current, e := s.journal().ReadSchedulerCapacity(ctx, slot.Request.ReservationID)
			if e != nil {
				return nil, e
			}
			if current.RetiredAt != nil {
				continue
			}
			if observation, ok := observations[slot.RunID]; ok && (observation.Outcome == "complete" || observation.Outcome == "fail" || observation.Outcome == "escalate" || observation.Outcome == "cancel") && observation.RecoveryHold == "" {
				if _, e = s.journal().RetireSchedulerCapacity(ctx, current, admissionstore.SchedulerCapacitySettlement{Terminal: &observation}); e != nil {
					return nil, e
				}
			} else if state.Compensated() {
				if e = s.releaseSchedulerSelection(ctx, b, q, current); e != nil {
					return nil, e
				}
			}
			continue
		}
		p := slot.Request
		p.Action = "resolve"
		result, e := schedulerCall(ctx, daemonproto.MethodSchedulerLease, p, b.AcquireSchedulerLease)
		if e != nil {
			return nil, errors.Join(ErrSchedulerRecoveryPending, e)
		}
		if result.State == "sealed_no_grant" {
			if _, e = s.journal().RetireSchedulerCapacity(ctx, slot, admissionstore.SchedulerCapacitySettlement{Negative: &result}); e != nil {
				return nil, e
			}
			continue
		}
		if slot.LeaseReceipt == nil {
			_, queue, e := s.selectTaskEnqueuer("")
			if e != nil {
				return nil, e
			}
			input := EnqueueInput{TaskID: result.Grant.Item.Key, AdmissionKey: result.AdmissionKey, SchedulerOrigin: &daemonproto.SchedulerDispatchOrigin{ProviderNamespace: result.ProviderNamespace, RepoRoot: result.RepoRoot, WorkKey: result.Grant.Item.Key, OccurrenceID: result.OccurrenceID, AdmissionKey: result.AdmissionKey}}
			identity, e := s.admissionIdentity("scheduler", queue, result.AdmissionKey, input, ConfigSnapshot{})
			if e != nil {
				return nil, e
			}
			slot, e = s.journal().AttachSchedulerOccurrence(ctx, slot, identity.Scope, result)
			if e != nil {
				return nil, e
			}
		}
		if result.GrantState == "released" {
			if _, e = s.journal().RetireSchedulerCapacity(ctx, slot, admissionstore.SchedulerCapacitySettlement{Resolved: &result}); e != nil {
				return nil, e
			}
		} else if e = s.releaseSchedulerSelection(ctx, b, q, slot); e != nil {
			return nil, e
		}
	}
	if pending != nil {
		pending = &schedulerDiscoveryComplete{pending}
	}
	return next, nil
}

func (s *Service) releaseSchedulerPreparations(ctx context.Context, q TaskEnqueuer, slot admissionstore.SchedulerCapacityRecord) error {
	pending, err := s.journal().UnpublishedSchedulerPreparations(ctx, slot)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	backend, err := poolBackend(ctx, q)
	if err != nil {
		return err
	}
	for _, raw := range pending {
		original, e := daemonproto.DecodeSchedulerDispatchPreparation(raw)
		if e != nil {
			return e
		}
		e = s.journal().WithPreparationLock(ctx, original.PreparationID, func() error {
			result, e := reservePreparation(ctx, q, backend, original)
			if e != nil {
				return e
			}
			body, e := json.Marshal(result)
			if e != nil {
				return e
			}
			if e = s.journal().RecordReservation(ctx, original.PreparationID, body, s.admissionNow()); e != nil {
				return e
			}
			return s.releasePreparation(ctx, backend, original.PreparationID)
		})
		if errors.Is(e, admissionstore.ErrPreparationBusy) {
			return schedulerPreparationBusy(slot, original.PreparationID, e)
		}
		if e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) releaseSchedulerSelection(ctx context.Context, b SchedulerBackend, q TaskEnqueuer, slot admissionstore.SchedulerCapacityRecord) error {
	if slot.LeaseReceipt == nil || slot.LeaseReceipt.Grant == nil {
		return ErrSchedulerRecoveryPending
	}
	if slot.RunID != "" {
		r, err := s.journal().SchedulerAdmission(ctx, slot)
		if err != nil {
			return err
		}
		state, err := s.journal().ReadSubmission(ctx, r)
		if err != nil || !state.Compensated() {
			return errors.Join(ErrSchedulerRecoveryPending, err)
		}
		backend, err := poolBackend(ctx, q)
		if err != nil {
			return err
		}
		intent, err := s.journal().BeginProviderEpoch(ctx, r)
		if err != nil {
			return err
		}
		opened, err := backend.Open(ctx, intent)
		if err != nil {
			return err
		}
		body, err := json.Marshal(opened)
		if err != nil {
			return err
		}
		epoch, err := s.journal().RecordProviderHandle(ctx, r, intent, body)
		if err != nil {
			return err
		}
		snapshot, err := readSchedulerTarget(ctx, q, backend, epoch)
		if err != nil {
			return err
		}
		if snapshot.transfer != nil {
			return s.retireRejectedScheduler(ctx, r, q, backend, epoch)
		}
	}
	if err := s.releaseSchedulerPreparationsForSelection(ctx, q, slot); err != nil {
		return err
	}
	request := slot.Request
	request.Action = "resolve"
	resolved, e := schedulerCall(ctx, daemonproto.MethodSchedulerLease, request, b.AcquireSchedulerLease)
	if e != nil {
		return errors.Join(ErrSchedulerRecoveryPending, e)
	}
	if resolved.GrantState == "released" {
		_, e = s.journal().RetireSchedulerCapacity(ctx, slot, admissionstore.SchedulerCapacitySettlement{Resolved: &resolved})
		return e
	}
	p := daemonproto.SchedulerNackParams{Version: 1, Acquisition: slot.LeaseReceipt.Grant.Acquisition, Reason: "unsubmitted scheduler selection released"}
	result, err := schedulerCall(ctx, daemonproto.MethodSchedulerNack, p, b.NackSchedulerAcquisition)
	if err != nil {
		return schedulerRecoveryFailure(daemonproto.MethodSchedulerNack, slot.Request.ProviderNamespace, slot.Request.RepoRoot, &slot, err)
	}
	_, err = s.journal().RetireSchedulerCapacity(ctx, slot, admissionstore.SchedulerCapacitySettlement{Released: &result})
	return err
}
func (s *Service) releaseSchedulerPreparationsForSelection(ctx context.Context, q TaskEnqueuer, slot admissionstore.SchedulerCapacityRecord) error {
	if slot.RunID != "" {
		return nil
	}
	return s.releaseSchedulerPreparations(ctx, q, slot)
}

// SubmitSchedulerWindow reserves quota before invoking the existing frontier
// lease, and submits at most one selected occurrence through Service/pool.
func (s *Service) SubmitSchedulerWindow(ctx context.Context, b SchedulerBackend, contract daemonproto.SchedulerDispatchContractResult, window daemonproto.FrontierWindow, limit int, producer string) (submitted bool, err error) {
	if err = s.checkAdmissionBinding(); err != nil {
		return false, err
	}
	q, queue, err := s.selectTaskEnqueuer("")
	if err != nil {
		return false, err
	}
	p := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: uuid.NewString(), ProviderNamespace: contract.ProviderNamespace, RepoRoot: s.deps.ProjectRoot, ProducerID: producer, Window: window}
	p.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(p)
	if err != nil {
		return false, err
	}
	unlock, err := s.journal().LockSchedulerSubmission(ctx, p.ReservationID)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	slot, _, err := s.journal().ReserveSchedulerCapacity(ctx, p, limit)
	if errors.Is(err, admissionstore.ErrSchedulerCapacity) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	slot, err = s.journal().MarkSchedulerLeaseIntent(ctx, slot)
	if err != nil {
		return false, err
	}
	lease, err := schedulerCall(ctx, daemonproto.MethodSchedulerLease, p, b.AcquireSchedulerLease)
	if err != nil {
		return false, schedulerRecoveryFailure(daemonproto.MethodSchedulerLease, p.ProviderNamespace, p.RepoRoot, &slot, err)
	}
	if lease.State == "sealed_no_grant" {
		_, err = s.journal().RetireSchedulerCapacity(ctx, slot, admissionstore.SchedulerCapacitySettlement{Negative: &lease})
		return false, err
	}
	origin := daemonproto.SchedulerDispatchOrigin{ProviderNamespace: lease.ProviderNamespace, RepoRoot: lease.RepoRoot, WorkKey: lease.Grant.Item.Key, OccurrenceID: lease.OccurrenceID, AdmissionKey: lease.AdmissionKey}
	identity, err := s.admissionIdentity("scheduler", queue, lease.AdmissionKey, EnqueueInput{TaskID: lease.Grant.Item.Key, SchedulerOrigin: &origin}, ConfigSnapshot{})
	if err != nil {
		return false, err
	}
	slot, err = s.journal().AttachSchedulerOccurrence(ctx, slot, identity.Scope, lease)
	if err != nil {
		return false, err
	}
	ctx, stopSelection := s.maintainSchedulerSelection(ctx, b, lease)
	defer stopSelection()
	defer func() {
		if cause := recover(); cause != nil {
			stopSchedulerRenewal(ctx)
			if cleanupErr := s.cleanupSchedulerSelection(ctx, b, q, slot); cleanupErr != nil {
				slog.ErrorContext(ctx, "scheduler panic retained recovery ownership", "error", cleanupErr)
			}
			panic(cause)
		}
	}()
	cfg, err := s.SnapshotConfig()
	if err == nil {
		var prepared *PreparedEnqueue
		prepared, err = s.PrepareSchedulerDispatch(ctx, EnqueueInput{Executor: cfg.DefaultExecutor}, lease, cfg)
		if err == nil {
			outcome, e := prepared.Submit(ctx)
			stopSchedulerRenewal(ctx)
			prepared.FinalizeSession(ctx)
			if outcome.SubmissionOutcome == SubmissionAccepted {
				return true, e
			}
			err = e
		}
	}
	stopSchedulerRenewal(ctx)
	return false, errors.Join(err, s.cleanupSchedulerSelection(ctx, b, q, slot))
}

func (s *Service) cleanupSchedulerSelection(ctx context.Context, b SchedulerBackend, q TaskEnqueuer, slot admissionstore.SchedulerCapacityRecord) error {
	cleanup, cancel := detachedCleanupContext(ctx, s.selectionCleanupDeadline)
	defer cancel()
	current, e := s.journal().ReadSchedulerCapacity(cleanup, slot.Request.ReservationID)
	if e == nil && current.RetiredAt == nil && current.LeaseReceipt != nil {
		e = s.releaseSchedulerSelection(cleanup, b, q, current)
	}
	return e
}
