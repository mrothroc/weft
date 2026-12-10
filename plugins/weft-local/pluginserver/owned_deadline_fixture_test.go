package pluginserver

import (
	"context"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type fixtureDeadline struct {
	context.Context
	cutoff time.Time
	cancel context.CancelCauseFunc
}

func newFixtureDeadline(parent context.Context, limit time.Duration) *fixtureDeadline {
	child, cancel := context.WithCancelCause(parent)
	cutoff := time.Now().Add(limit)
	if inherited, ok := parent.Deadline(); ok && inherited.Before(cutoff) {
		cutoff = inherited
	}
	return &fixtureDeadline{Context: child, cutoff: cutoff, cancel: cancel}
}

func (c *fixtureDeadline) Deadline() (time.Time, bool) { return c.cutoff, true }

func (c *fixtureDeadline) Err() error {
	if context.Cause(c.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

func (c *fixtureDeadline) expire() { c.cancel(context.DeadlineExceeded) }
func (c *fixtureDeadline) stop()   { c.cancel(context.Canceled) }

type fixtureTimer struct {
	t     *testing.T
	owner string
	limit time.Duration
	fired chan struct{}
	mu    sync.Mutex
	armed time.Time
	tick  time.Duration
	sent  bool
}

func newFixtureTimer(t *testing.T, owner string, limit time.Duration) *fixtureTimer {
	return &fixtureTimer{t: t, owner: owner, limit: limit, fired: make(chan struct{})}
}

func (f *fixtureTimer) attach(ctx context.Context, realOwners ...string) context.Context {
	return execproc.WithTimeoutSource(ctx, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		if arm.Owner == f.owner {
			f.mu.Lock()
			defer f.mu.Unlock()
			if !f.armed.IsZero() || arm.Duration <= 0 || arm.Duration > f.limit ||
				f.owner != "dispatch-detached-cleanup" && arm.Duration != f.limit {
				f.t.Errorf("unexpected %s arm: %+v (limit %s, prior %s)", f.owner, arm, f.limit, f.armed)
			}
			f.armed = time.Now()
			f.tick = arm.Duration
			f.t.Logf("timer armed owner=%s duration=%s", arm.Owner, arm.Duration)
			return f.fired
		}
		for _, real := range realOwners {
			if arm.Owner == real {
				fired := make(chan struct{})
				timer := time.AfterFunc(arm.Duration, func() { close(fired) })
				f.t.Cleanup(func() { timer.Stop() })
				return fired
			}
		}
		f.t.Errorf("unexpected timer arm: %+v", arm)
		return nil
	})
}

func (f *fixtureTimer) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent {
		return f.armed.Add(f.tick)
	}
	return f.armed
}

func (f *fixtureTimer) expire(ctx context.Context) error {
	if !f.fire() {
		return context.Canceled
	}
	start := time.Now()
	select {
	case <-ctx.Done():
		f.t.Logf("timer observed owner=%s fire_to_done=%s err=%v", f.owner, time.Since(start), ctx.Err())
		return ctx.Err()
	case <-f.t.Context().Done():
		return f.t.Context().Err()
	case <-time.After(5 * time.Second):
		f.t.Errorf("expiry did not reach %s consumer", f.owner)
		return context.Canceled
	}
}

func (f *fixtureTimer) fire() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.armed.IsZero() || f.sent {
		f.t.Errorf("cannot expire %s: expected one live arm", f.owner)
		return false
	}
	f.sent = true
	close(f.fired)
	f.t.Logf("timer fired owner=%s arm_to_fire=%s", f.owner, time.Since(f.armed))
	return true
}

// restrictFixtureTimers attaches named sources without changing unrelated
// timers on the same invocation.
func restrictFixtureTimers(ctx context.Context, source execproc.OwnedTimeoutSource, owners ...string) context.Context {
	return execproc.OwnedTimeoutSourceContext(ctx, execproc.WithTimeoutSource(ctx, nil, source), owners...)
}
