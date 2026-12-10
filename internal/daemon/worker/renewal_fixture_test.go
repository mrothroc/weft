package worker

import (
	"context"
	"errors"
	"sync"
	"time"
	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
)

// Older loop tests focus on reporting, gates and cleanup. Supply explicit
// finite authority so those tests continue reaching their intended paths;
// missing-renewal tests call the production constructor directly.
type fixtureRenewalLeaser struct {
	TaskLeaser
	mu      sync.Mutex
	ttls    map[string]time.Duration
	cadence time.Duration
}

func (f *fixtureRenewalLeaser) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	if f.TaskLeaser == nil {
		return nil, executor.ErrNoTasks
	}
	lease, err := f.TaskLeaser.LeaseTask(ctx)
	if lease != nil {
		if lease.LeaseTimeout <= 0 {
			lease.LeaseTimeout = time.Minute
		}
		f.mu.Lock()
		f.ttls[lease.LeaseToken] = lease.LeaseTimeout
		f.mu.Unlock()
	}
	return lease, err
}
func (f *fixtureRenewalLeaser) RenewLease(ctx context.Context, ref executor.LeaseRef) (coreworker.LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref || ref.Generation == "" {
		return coreworker.LeaseRenewal{}, errors.New("fixture requires complete bound reference")
	}
	f.mu.Lock()
	ttl := f.ttls[ref.Token]
	cadence := f.cadence
	f.mu.Unlock()
	if ttl == 0 {
		ttl = time.Minute
	}
	ttl = min(ttl, 10*cadence)
	now := time.Now().UTC()
	return coreworker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(ttl)}, nil
}

type fixtureRenewalLifecycle struct {
	WorkerLifecycle
	leaser *fixtureRenewalLeaser
}

func (f fixtureRenewalLifecycle) Register(ctx context.Context, id coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	r, err := f.WorkerLifecycle.Register(ctx, id)
	if r.HeartbeatInterval <= 0 {
		r.HeartbeatInterval = time.Second
	}
	f.leaser.mu.Lock()
	f.leaser.cadence = r.HeartbeatInterval
	f.leaser.mu.Unlock()
	return r, err
}
func newTestWorkerLoop(leaser TaskLeaser, reporter executor.TaskSource, lifecycle WorkerLifecycle, factory EngineFactory, provisioner executor.Provisioner, gates executor.GateRunnerIface, id coreworker.WorkerIdentity, parallel int, poll, backoff time.Duration) *WorkerLoop {
	f := &fixtureRenewalLeaser{TaskLeaser: leaser, ttls: map[string]time.Duration{}, cadence: time.Second}
	if lifecycle != nil {
		lifecycle = fixtureRenewalLifecycle{lifecycle, f}
	}
	loop := NewWorkerLoop(f, reporter, lifecycle, factory, provisioner, gates, id, parallel, poll, backoff)
	return loop
}

func (f *fixtureRenewalLeaser) ResolveRunBinding(ctx context.Context, b executor.LeaseBinding) (executor.RunBinding, error) {
	p, ok := f.TaskLeaser.(coreworker.RunBindingResolver)
	if !ok {
		return executor.RunBinding{}, errors.New("fixture resolver unavailable")
	}
	return p.ResolveRunBinding(ctx, b)
}
