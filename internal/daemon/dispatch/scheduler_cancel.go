package dispatch

import (
	"context"
	"errors"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// CancelSchedulerTask resolves one durable occurrence, freezes its exact source
// or candidate and lets the existing provider authority compare it at effect.
// handled=false preserves cancellation of unrelated, non-scheduler queue work.
func (s *Service) CancelSchedulerTask(ctx context.Context, task string) (handled bool, err error) {
	if !filepath.IsAbs(s.deps.ProjectRoot) {
		return false, nil
	}
	if err = s.checkAdmissionBinding(); err != nil {
		return true, err
	}
	slots, err := s.journal().OutstandingSchedulerCapacity(ctx, s.deps.ProjectRoot)
	if err != nil {
		return true, err
	}
	var found *admissionstore.SchedulerCapacityRecord
	uncertain := false
	for _, slot := range slots {
		if slot.LeaseReceipt == nil || slot.LeaseReceipt.Grant == nil {
			uncertain = true
			continue
		}
		if slot.LeaseReceipt.Grant.Item.Key != task {
			continue
		}
		if found != nil {
			return true, daemonproto.ErrorWithKind("CONFLICT", "multiple outstanding scheduler occurrences", daemonproto.ErrorKindLifecycleConflict)
		}
		copy := slot
		found = &copy
	}
	if found == nil {
		if uncertain {
			return true, ErrSchedulerRecoveryPending
		}
		return false, nil
	}
	q, _, err := s.selectTaskEnqueuer("")
	if err != nil {
		return true, err
	}
	backend, ok := q.(SchedulerBackend)
	if !ok {
		return true, NewProviderLifecycleUnavailable("selected daemon provider", "exact scheduler cancellation", nil)
	}
	contract, err := s.SchedulerContract(ctx, backend)
	if err != nil {
		return true, err
	}
	slot := *found
	if slot.Request.ProviderNamespace != contract.ProviderNamespace {
		return true, daemonproto.ErrorWithKind("CONFLICT", "scheduler provider namespace changed", daemonproto.ErrorKindLifecycleNamespace)
	}
	lease := slot.LeaseReceipt
	p := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: lease.ProviderNamespace, RepoRoot: lease.RepoRoot, WorkKey: task, OccurrenceID: lease.OccurrenceID, AdmissionKey: lease.AdmissionKey}}
	if slot.RunID == "" {
		source := lease.Grant.Acquisition
		p.Source = &source
	} else {
		record, e := s.journal().SchedulerAdmission(ctx, slot)
		if e != nil {
			return true, e
		}
		target, e := s.journal().CurrentProviderTarget(ctx, record)
		if errors.Is(e, admissionstore.ErrEffectBusy) {
			// Reuse the normal lifecycle opener only under its existing effect lock.
			// A live submitter is never displaced or waited out by cancellation.
			e = s.journal().WithOccurrenceEffectLock(ctx, record, func() error {
				if e := s.checkAdmissionBinding(); e != nil {
					return e
				}
				var err error
				target, err = s.journal().CurrentProviderTarget(ctx, record)
				if !errors.Is(err, admissionstore.ErrEffectBusy) {
					return err
				}
				state, err := s.journal().ReadSubmission(ctx, record)
				if err != nil {
					return err
				}
				_, target, _, err = s.openProviderEpoch(ctx, record, q, state)
				return err
			})
		}
		if e != nil {
			return true, e
		}
		if target.Binding.RunID != slot.RunID || target.Binding.ProviderAdmissionKey != slot.ProviderAdmissionKey || target.Binding.AdmissionKey != p.Origin.AdmissionKey {
			return true, daemonproto.ErrorWithKind("CONFLICT", "scheduler cancellation identity changed", daemonproto.ErrorKindLifecycleFenced)
		}
		p.Target = &target
	}
	p.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(p)
	if err != nil {
		return true, err
	}
	p.EffectID = "scheduler-cancel:" + p.CommandDigest
	if p.Target != nil {
		record, e := s.journal().SchedulerAdmission(ctx, slot)
		if e != nil {
			return true, e
		}
		if e = s.journal().RememberSchedulerCancellation(ctx, record, p); e != nil {
			return true, e
		}
	}
	result, err := schedulerCall(ctx, daemonproto.MethodSchedulerDispatchCancel, p, backend.CancelSchedulerDispatch)
	if err != nil {
		return true, err
	}
	if result.Result == "already_settled" {
		return true, daemonproto.ErrorWithKind("CONFLICT", "scheduler occurrence already settled", daemonproto.ErrorKindLifecycleFenced)
	}
	if result.Result != "applied" {
		return true, ErrSchedulerRecoveryPending
	}
	return true, nil
}
