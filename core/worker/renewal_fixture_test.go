package worker

import (
	"context"
	"errors"
	"sync"
	"time"
	"wefthq.dev/weft/core/executor"
)

// fixtureHeartbeatInterval leaves ten pulses inside one-second heartbeat
// assertions while allowing scheduler stalls during initial renewal. The
// fixture acknowledgment remains finite at ten intervals (one second).
const fixtureHeartbeatInterval = 100 * time.Millisecond

// Older loop tests focus on reporting, gates and cleanup. Supply explicit
// finite authority so those tests continue reaching their intended paths;
// missing-renewal tests call the production constructor directly.
type fixtureRenewalLeaser struct {
	resolver RunBindingResolver
	savedRun executor.RunBinding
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
func (f *fixtureRenewalLeaser) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref || ref.Generation == "" {
		return LeaseRenewal{}, errors.New("fixture requires complete bound reference")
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
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(ttl)}, nil
}

type fixtureRenewalLifecycle struct {
	WorkerLifecycle
	leaser *fixtureRenewalLeaser
}

func (f fixtureRenewalLifecycle) Register(ctx context.Context, id WorkerIdentity) (RegisterResponse, error) {
	r, err := f.WorkerLifecycle.Register(ctx, id)
	if r.HeartbeatInterval <= 0 {
		r.HeartbeatInterval = time.Second
	}
	f.leaser.mu.Lock()
	f.leaser.cadence = r.HeartbeatInterval
	f.leaser.mu.Unlock()
	return r, err
}
func newTestWorkerLoop(leaser TaskLeaser, reporter executor.TaskSource, lifecycle WorkerLifecycle, factory EngineFactory, provisioner executor.Provisioner, gates executor.GateRunnerIface, id WorkerIdentity, parallel int, poll, backoff time.Duration) *WorkerLoop {
	f := &fixtureRenewalLeaser{TaskLeaser: leaser, ttls: map[string]time.Duration{}, cadence: time.Second}
	if lifecycle != nil {
		lifecycle = fixtureRenewalLifecycle{lifecycle, f}
	}
	loop := NewWorkerLoop(f, reporter, lifecycle, factory, provisioner, gates, id, parallel, poll, backoff)
	loop.runs.cadence = time.Second // Direct per-task unit calls have no Register ceremony.
	return loop
}

func (f *fixtureRenewalLeaser) ResolveRunBinding(ctx context.Context, b executor.LeaseBinding) (executor.RunBinding, error) {
	if f.resolver != nil {
		return f.resolver.ResolveRunBinding(ctx, b)
	}
	if f.savedRun.Validate() == nil && f.savedRun.Lease == b.Lease {
		return f.savedRun, nil
	}
	p, ok := f.TaskLeaser.(RunBindingResolver)
	if !ok {
		return executor.RunBinding{}, errors.New("fixture saved grant resolver unavailable")
	}
	return p.ResolveRunBinding(ctx, b)
}
