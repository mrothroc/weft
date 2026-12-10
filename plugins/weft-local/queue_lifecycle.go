package weftlocal

import (
	"context"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

func (p *SDLCQueueProvider) AdmissionTime() time.Time { return p.clock() }
func (p *SDLCQueueProvider) NotifyAcquisitionLoss(ctx context.Context, w queuecontract.WorkLease) error {
	_, err := p.UpdateAcquisition(ctx, hostproto.SchedulerAcquisitionFromLease(w), daemonproto.MethodSchedulerLeaseLost, 0)
	return err
}

// A capture is looked up by its opaque token only. Task identity never selects
// a replacement acquisition. Durable admission remains owned by the ledger.
func (p *SDLCQueueProvider) Acquisition(token string) (daemonproto.SchedulerAcquisition, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.leases[token]
	if s == nil {
		return daemonproto.SchedulerAcquisition{}, daemonproto.ErrorWithKind("CONFLICT", "scheduler acquisition unavailable", daemonproto.ErrorKindLifecycleFenced)
	}
	return s.acquisition, nil
}
func (p *SDLCQueueProvider) capturedAcquisition(ctx context.Context, token string) (daemonproto.SchedulerAcquisition, error) {
	if err := ctx.Err(); err != nil {
		return daemonproto.SchedulerAcquisition{}, err
	}
	if w, ok := queuecontract.AcquisitionFromContext(ctx); ok {
		if w.LeaseToken != token {
			return daemonproto.SchedulerAcquisition{}, daemonproto.ErrorWithKind("CONFLICT", "scheduler capture mismatch", daemonproto.ErrorKindLifecycleFenced)
		}
		return hostproto.SchedulerAcquisitionFromLease(w), nil
	}
	return p.Acquisition(token)
}
func (p *SDLCQueueProvider) UpdateAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, operation string, by time.Duration) (time.Time, error) {
	return p.updateAcquisition(ctx, a, operation, by, nil)
}
func (p *SDLCQueueProvider) updateAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, operation string, by time.Duration, retry *bool) (time.Time, error) {
	port, ok := p.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return time.Time{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	full, ok := p.store.(storage.Store)
	if !ok {
		return time.Time{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	svc := p.taskService(full)
	expiry, err := port.UpdateSchedulerAcquisition(ctx, a, operation, by, p.clock, func(tx storage.Store) error {
		task, e := tx.GetTask(ctx, a.TaskID)
		if e != nil {
			return e
		}
		decision, e := ClassifySchedulerTask(task, p.agentID)
		if e != nil {
			return e
		}
		if retry != nil {
			*retry = decision.Retry
		}
		if !decision.Release {
			return nil
		}
		_, e = svc.InTransaction(tx).ReleaseAudited(ctx, a.TaskID, p.agentID, "scheduler released acquisition")
		return e
	})
	if err == nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if state := p.leases[a.Lease.Token]; state != nil && state.acquisition == a {
			if operation == daemonproto.MethodSchedulerExtend {
				state.expiresAt = expiry
			} else {
				p.discardRoutingCaptureLocked(a, operation == daemonproto.MethodSchedulerAck)
			}
		}
	}
	return expiry, err
}

func (p *SDLCQueueProvider) ApplyLifecycle(ctx context.Context, params daemonproto.SchedulerLifecycleApplyParams) (daemonproto.SchedulerLifecycleApplyResult, error) {
	port, ok := p.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return daemonproto.SchedulerLifecycleApplyResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	full, ok := p.store.(storage.Store)
	if !ok {
		return daemonproto.SchedulerLifecycleApplyResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	svc := p.taskService(full)
	return svc.ApplySchedulerLifecycle(ctx, port, params, p.clock)
}
func (p *SDLCQueueProvider) failAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, reason string) error {
	c := daemonproto.SchedulerLifecycleCommand{Kind: "fail", Reason: &reason}
	d, err := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		return err
	}
	_, err = p.ApplyLifecycle(ctx, daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: uuid.NewString(), CommandDigest: d, Command: c})
	return err
}

// Routing cache cleanup cannot authorize effects or reset a successor's attempt
// bookkeeping. Durable admission has already completed in the common writer.
func (p *SDLCQueueProvider) discardRoutingCaptureLocked(a daemonproto.SchedulerAcquisition, reset bool) {
	if state := p.leases[a.Lease.Token]; state != nil && state.acquisition == a {
		delete(p.leases, a.Lease.Token)
		p.invalidateCacheLocked()
	}
	if reset {
		for _, state := range p.leases {
			if state.taskID == a.TaskID && state.acquisition != a {
				return
			}
		}
		delete(p.attempts, a.TaskID)
	}
}
