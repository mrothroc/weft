package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/queuecontract"
)

type leaseTestTimer struct{ stop func() bool }

func (t leaseTestTimer) Stop() bool { return t.stop() }

type leaseAlarm struct {
	at      time.Time
	fn      func()
	stopped bool
}
type leaseTestClock struct {
	mu     sync.Mutex
	now    time.Time
	alarms []*leaseAlarm
}

func (c *leaseTestClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *leaseTestClock) AfterFunc(d time.Duration, fn func()) QueueLeaseTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := &leaseAlarm{at: c.now.Add(d), fn: fn}
	c.alarms = append(c.alarms, a)
	return leaseTestTimer{func() bool { c.mu.Lock(); defer c.mu.Unlock(); was := !a.stopped; a.stopped = true; return was }}
}
func (c *leaseTestClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var callbacks []func()
	for _, a := range c.alarms {
		if !a.stopped && !a.at.After(c.now) {
			a.stopped = true
			callbacks = append(callbacks, a.fn)
		}
	}
	c.mu.Unlock()
	for _, fn := range callbacks {
		fn()
	}
}

type leaseRenewQueue struct {
	queuecontract.Queue
	mu     sync.Mutex
	expiry time.Time
	calls  int
	change func(context.Context, time.Time) (time.Time, error)
}

func (q *leaseRenewQueue) Extend(ctx context.Context, _ string, by time.Duration) (time.Time, error) {
	q.mu.Lock()
	q.calls++
	expected := q.expiry.Add(by)
	change := q.change
	q.mu.Unlock()
	if change != nil {
		return change(ctx, expected)
	}
	q.mu.Lock()
	q.expiry = expected
	q.mu.Unlock()
	return expected, nil
}
func (q *leaseRenewQueue) count() int { q.mu.Lock(); defer q.mu.Unlock(); return q.calls }
func leaseEventually(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for !ok() {
		select {
		case <-deadline:
			t.Fatal("lease transition not observed")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}
func newLeaseTestOwner(t *testing.T, lifetime time.Duration) (*QueueLeaseOwner, *leaseTestClock, *leaseRenewQueue) {
	t.Helper()
	c := &leaseTestClock{now: time.Now()}
	q := &leaseRenewQueue{expiry: c.Now().Add(9 * time.Second)}
	o, err := NewQueueLeaseOwner(t.Context(), q, queuecontract.WorkLease{LeaseToken: "actual-queue-token", Item: queuecontract.WorkItem{Key: "task"}, ExpiresAt: q.expiry}, lifetime, QueueLeaseOptions{Now: c.Now, AfterFunc: c.AfterFunc})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.Retire)
	return o, c, q
}
func TestSchedulerLeaseRenewal_BoundCannotBeExtended(t *testing.T) {
	o, c, q := newLeaseTestOwner(t, 4*time.Second)
	original := o.Deadline()
	c.advance(3 * time.Second)
	if q.count() != 0 || !o.Deadline().Equal(original) {
		t.Fatal("original beyond-cap grant was extended or shortened")
	}
	c.advance(time.Second)
	n := q.count()
	if !o.MaintenanceClosed() || o.Context().Err() != nil || !o.CanSettle() {
		t.Fatal("cutoff revoked remaining authority or failed to stop maintenance")
	}
	c.advance(3 * time.Second)
	if q.count() != n {
		t.Fatal("maintenance restarted after bound")
	}
	c.advance(6 * time.Second)
	leaseEventually(t, func() bool { return !o.CanSettle() })
	if o.Context().Err() == nil {
		t.Fatal("independent expiry watch stopped at cutoff")
	}
}
func TestSchedulerLeaseRenewal_DeadlineAndReplyValidation(t *testing.T) {
	t.Run("invalid initial grant", testSchedulerInvalidInitialGrant)
	for _, kind := range []string{"generic", "unknown", "nonadvancing", "oversized", "late", "hung"} {
		t.Run(kind, func(t *testing.T) {
			o, c, q := newLeaseTestOwner(t, time.Minute)
			q.mu.Lock()
			q.change = func(ctx context.Context, expected time.Time) (time.Time, error) {
				switch kind {
				case "generic":
					return time.Time{}, errors.New("transport error")
				case "unknown":
					return time.Time{}, queuecontract.ErrLeaseUnknown
				case "nonadvancing":
					return expected.Add(-3 * time.Second), nil
				case "oversized":
					return expected.Add(time.Second), nil
				case "late", "hung":
					<-ctx.Done()
					return expected, nil
				}
				return expected, nil
			}
			q.mu.Unlock()
			c.advance(3 * time.Second)
			leaseEventually(t, func() bool { return q.count() == 1 })
			if kind == "late" || kind == "hung" {
				c.advance(6 * time.Second)
			}
			leaseEventually(t, func() bool { return !o.CanSettle() })
			if o.Context().Err() == nil {
				t.Fatal("loss did not cancel execution")
			}
		})
	}
	t.Run("no banking", func(t *testing.T) {
		o, c, q := newLeaseTestOwner(t, time.Minute)
		for i := 1; i <= 5; i++ {
			c.advance(3 * time.Second)
			leaseEventually(t, func() bool { return q.count() == i })
			leaseEventually(t, func() bool { return o.Deadline().After(c.Now().Add(8 * time.Second)) })
			if o.Deadline().After(c.Now().Add(9 * time.Second)) {
				t.Fatal("renewal accumulated time")
			}
		}
	})
}

func TestSchedulerLeaseRenewal_SettlementRaces(t *testing.T) {
	o, c, q := newLeaseTestOwner(t, time.Minute)
	entered := make(chan struct{})
	release := make(chan struct{})
	q.mu.Lock()
	q.change = func(_ context.Context, expected time.Time) (time.Time, error) {
		close(entered)
		<-release
		return expected, nil
	}
	q.mu.Unlock()
	c.advance(3 * time.Second)
	<-entered
	o.StopMaintenance()
	before := o.Deadline()
	close(release)
	c.advance(time.Second)
	if !o.Deadline().Equal(before) {
		t.Fatal("late settlement reply granted authority")
	}
}

func TestSchedulerLeaseRenewal_CutoffCallbackDelay(t *testing.T) {
	o, c, q := newLeaseTestOwner(t, 4*time.Second)
	// Deliberately postpone the alarm callback: synchronous admission must still
	// respect the originally captured cutoff.
	c.mu.Lock()
	c.now = c.now.Add(5 * time.Second)
	c.mu.Unlock()
	_ = o.renew()
	if q.count() != 0 || !o.MaintenanceClosed() || o.Context().Err() != nil {
		t.Fatal("late cutoff callback allowed renewal or revoked authority")
	}
}

func testSchedulerInvalidInitialGrant(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, token string
		expiry      time.Time
		lifetime    time.Duration
	}{
		{"missing token", "", now.Add(time.Minute), time.Minute},
		{"expired", "token", now, time.Minute},
		{"zero cadence", "token", now.Add(2 * time.Nanosecond), time.Minute},
		{"unrepresentable validity", "token", now.AddDate(1000, 0, 0), time.Minute},
		{"no bound", "token", now.Add(time.Minute), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, err := NewQueueLeaseOwner(t.Context(), nil, queuecontract.WorkLease{LeaseToken: tc.token, ExpiresAt: tc.expiry}, tc.lifetime, QueueLeaseOptions{Now: func() time.Time { return now }})
			if err == nil {
				o.Retire()
				t.Fatal("unusable acquisition admitted")
			}
		})
	}
}

// Model the interval after synchronous parent cancellation reaches the owner's
// context but before its asynchronous maintenance callback gets scheduled.
func TestSchedulerLeaseRenewal_ParentShutdownDoesNotLoseAuthority(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "before renewal"
		if pending {
			name = "pending renewal"
		}
		t.Run(name, func(t *testing.T) {
			parent, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			c := &leaseTestClock{now: time.Now()}
			q := &leaseRenewQueue{expiry: c.Now().Add(9 * time.Second)}
			o, err := NewQueueLeaseOwner(parent, q, queuecontract.WorkLease{LeaseToken: "shutdown-token", ExpiresAt: q.expiry}, time.Minute, QueueLeaseOptions{Now: c.Now, AfterFunc: c.AfterFunc})
			if err != nil {
				t.Fatal(err)
			}
			defer o.Retire()
			// Suppress only the housekeeping callback, not context cancellation.
			// Invoke that callback below after observing the renewal result.
			if !o.parentStop() {
				t.Fatal("parent callback already ran")
			}
			started := make(chan struct{})
			q.change = func(ctx context.Context, _ time.Time) (time.Time, error) {
				close(started)
				<-ctx.Done()
				return time.Time{}, ctx.Err()
			}
			c.mu.Lock()
			c.now = c.now.Add(3 * time.Second)
			c.mu.Unlock()
			result := make(chan error, 1)
			if pending {
				go func() { result <- o.renew() }()
				<-started
				shutdown()
			} else {
				shutdown()
				go func() { result <- o.renew() }()
			}
			select {
			case err := <-result:
				if err != nil {
					t.Errorf("shutdown was classified as lease loss: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("renewal did not stop on shutdown")
			}
			if !o.MaintenanceClosed() || !o.CanSettle() {
				t.Error("shutdown must stop renewal while retaining authority for immediate Nack")
			}
			if o.forwardCtx.Err() != nil {
				t.Error("shutdown incorrectly revoked grace-period event forwarding")
			}
			if !pending && q.count() != 0 {
				t.Error("renewal sent after parent shutdown")
			}
			o.StopMaintenance()
		})
	}
}
