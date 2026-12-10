//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// The previous fixture's eight-second join convention is retained only for
// invocations without a test deadline. Normal go test deadlines supply the bound.
func lifecycleDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, hasDeadline := t.Deadline()
	bound, err := fixtureDeadline(time.Now(), deadline, hasDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return bound
}
func fixtureDeadline(now, deadline time.Time, hasDeadline bool) (time.Time, error) {
	if !hasDeadline {
		return now.Add(8 * time.Second), nil
	}
	bound := deadline.Add(-executor.TerminalDrainBudget)
	if !bound.After(now) {
		return time.Time{}, errors.New("test deadline too close: insufficient terminal drain budget")
	}
	return bound, nil
}
func lifecycleWaitContext(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithDeadline(t.Context(), lifecycleDeadline(t))
}

// Keep core's real admission, renewal controller, workspace guard, finalizer and
// event session. Only authority time/transport is injected through existing ports.
type semanticAuthority struct {
	grant adhoclease.Grant
	now   func() time.Time
}

func newSemanticAuthority(grant adhoclease.Grant, now func() time.Time) (*semanticAuthority, error) {
	if now == nil {
		return nil, errors.New("semantic authority requires a fixed clock")
	}
	return &semanticAuthority{grant: grant, now: now}, nil
}

func (*semanticAuthority) LeaseTask(context.Context) (*executor.TaskLease, error) { return nil, nil }
func (a *semanticAuthority) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	if a == nil || a.now == nil {
		return worker.LeaseRenewal{}, errors.New("semantic authority requires a fixed clock")
	}
	now := a.now()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(a.grant.TTL)}, nil
}

type renewalTiming struct {
	start, end, deadline time.Time
	err                  error
}

func (s renewalTiming) budgetLabel() string {
	if s.deadline.IsZero() {
		return "no deadline"
	}
	return s.deadline.Sub(s.start).String()
}

type timedAuthority struct {
	authority *adhoclease.Authority
	t         *testing.T
	grant     adhoclease.Grant
	mu        sync.Mutex
	samples   []renewalTiming
}

func (a *timedAuthority) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	return a.authority.LeaseTask(ctx)
}
func (a *timedAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	sample := renewalTiming{start: time.Now()}
	sample.deadline, _ = ctx.Deadline()
	ack, err := a.authority.RenewLease(ctx, ref)
	sample.end = time.Now()
	sample.err = err
	a.mu.Lock()
	a.samples = append(a.samples, sample)
	a.mu.Unlock()
	return ack, err
}
func (a *timedAuthority) report(outcome error) {
	a.mu.Lock()
	samples := append([]renewalTiming(nil), a.samples...)
	a.mu.Unlock()
	for cause := outcome; cause != nil; cause = errors.Unwrap(cause) {
		a.t.Logf("REAL outcome cause %T: %v", cause, cause)
	}
	var maximum, gap time.Duration
	for i, s := range samples {
		maximum = max(maximum, s.end.Sub(s.start))
		if i > 0 {
			gap = max(gap, s.start.Sub(samples[i-1].start))
		}
		if outcome != nil {
			a.t.Logf("REAL renewal[%d] cadence=%s TTL=%s RPC-budget=%s latency=%s error=%v", i, a.grant.Cadence, a.grant.TTL, s.budgetLabel(), s.end.Sub(s.start), s.err)
		}
	}
	a.t.Logf("REAL renewal summary cadence=%s TTL=%s calls=%d max-latency=%s max-start-gap=%s outcome=%v", a.grant.Cadence, a.grant.TTL, len(samples), maximum, gap, outcome)
}

// Wakes the test on a real census from execproc's existing observation loop,
// after durable Started evidence. It never creates process evidence itself.
type treeEventProbe struct {
	delegate execproc.ProcessIdentityProbe
	tree     chan []execproc.ProcessIdentity
	errors   chan error
	group    atomic.Int64
}

func (p *treeEventProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	id, err := p.delegate.Capture(ctx, pid)
	if err == nil {
		p.group.CompareAndSwap(0, int64(id.Group))
	}
	return id, err
}
func (p *treeEventProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	census, err := p.delegate.Census(ctx)
	if err != nil {
		select {
		case p.errors <- err:
		default:
		}
		return census, err
	}
	group := int(p.group.Load())
	var owned []execproc.ProcessIdentity
	for _, id := range census {
		if group > 0 && id.Group == group && !id.Zombie {
			owned = append(owned, id)
		}
	}
	if len(owned) >= 3 {
		select {
		case p.tree <- owned:
		default:
		}
	}
	return census, nil
}
