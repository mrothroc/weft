package scheduler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/queuecontract"
)

type acknowledgmentQueue struct {
	queuecontract.Queue
	mu     sync.Mutex
	expiry time.Time
	deltas []time.Duration
	reply  func(context.Context, time.Time) (time.Time, error)
}

func (q *acknowledgmentQueue) Extend(ctx context.Context, token string, by time.Duration) (time.Time, error) {
	if token != "ack-token" {
		return time.Time{}, errors.New("wrong acquisition token")
	}
	q.mu.Lock()
	expected := q.expiry.Add(by)
	q.deltas = append(q.deltas, by)
	fn := q.reply
	q.mu.Unlock()
	next := expected
	var err error
	if fn != nil {
		next, err = fn(ctx, expected)
	}
	if err == nil {
		q.mu.Lock()
		q.expiry = next
		q.mu.Unlock()
	}
	return next, err
}
func ackSetTime(c *leaseTestClock, at time.Time) { c.mu.Lock(); c.now = at; c.mu.Unlock() }
func newAcknowledgmentOwner(t *testing.T, window, cap time.Duration) (*QueueLeaseOwner, *leaseTestClock, *acknowledgmentQueue) {
	t.Helper()
	c := &leaseTestClock{now: time.Now()}
	q := &acknowledgmentQueue{expiry: c.Now().Add(window)}
	o, err := NewQueueLeaseOwner(t.Context(), q, queuecontract.WorkLease{LeaseToken: "ack-token", ExpiresAt: q.expiry}, cap, QueueLeaseOptions{Now: c.Now, AfterFunc: c.AfterFunc})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.Retire)
	return o, c, q
}
func acknowledgedDeadline(e, s time.Time, w time.Duration) time.Time {
	e = e.Round(0)
	s = s.Round(0)
	tau := min(w/100, 100*time.Millisecond)
	v := e.Sub(s) - tau
	return e.Add(-tau - min(v/100, 100*time.Millisecond))
}
func TestSchedulerLeaseRenewal_AdvancingAcknowledgmentAccepted(t *testing.T) {
	for _, offset := range []time.Duration{time.Microsecond, -time.Microsecond} {
		t.Run(offset.String(), func(t *testing.T) {
			o, c, q := newAcknowledgmentOwner(t, 9*time.Second, time.Minute)
			s := c.Now().Add(3 * time.Second)
			ackSetTime(c, s)
			expected := s.Add(o.window + offset)
			q.reply = func(context.Context, time.Time) (time.Time, error) { return expected, nil }
			if err := o.renew(); err != nil {
				t.Fatalf("immediate advancing acknowledgment rejected: %v", err)
			}
			if !o.expiry.Equal(expected) {
				t.Fatalf("expiry=%s, want acknowledged %s", o.expiry, expected)
			}
			if want := acknowledgedDeadline(expected, s, o.window); !o.Deadline().Equal(want) {
				t.Fatalf("deadline=%s, want confirmed deadline %s", o.Deadline(), want)
			}
		})
	}
}
func TestSchedulerLeaseRenewal_AcknowledgmentProviderShapes(t *testing.T) {
	for _, shape := range []string{"fixture additive", "SDLC additive", "stdio forwards deadline", "runtime rolling ignores by"} {
		t.Run(shape, func(t *testing.T) {
			o, c, q := newAcknowledgmentOwner(t, time.Minute, time.Hour)
			for i := 0; i < 3; i++ {
				s := c.Now().Add(20 * time.Second)
				ackSetTime(c, s)
				q.reply = func(ctx context.Context, expected time.Time) (time.Time, error) {
					if err := ctx.Err(); err != nil {
						return time.Time{}, err
					}
					if shape == "SDLC additive" && !c.Now().Before(q.expiry) {
						return time.Time{}, queuecontract.ErrLeaseUnknown
					}
					if shape == "runtime rolling ignores by" {
						return c.Now().Add(time.Minute + time.Microsecond), nil
					}
					return expected, nil
				}
				if err := o.renew(); err != nil {
					t.Fatal(err)
				}
				if !o.expiry.Equal(q.expiry) || !o.Deadline().Equal(acknowledgedDeadline(q.expiry, s, o.window)) {
					t.Fatal("provider deadline was not adopted")
				}
			}
		})
	}
}
func TestSchedulerLeaseRenewal_AcknowledgedExpiryDrivesAuthority(t *testing.T) {
	o, c, q := newAcknowledgmentOwner(t, 9*time.Second, time.Minute)
	s := c.Now().Add(3 * time.Second)
	ackSetTime(c, s)
	e := s.Add(7 * time.Second)
	q.reply = func(context.Context, time.Time) (time.Time, error) { return e, nil }
	if err := o.renew(); err != nil {
		t.Fatal(err)
	}
	d := acknowledgedDeadline(e, s, o.window)
	if !o.Deadline().Equal(d) {
		t.Fatal("deadline used requested target instead of acknowledged expiry")
	}
	c.mu.Lock()
	nextAlarm := c.alarms[len(c.alarms)-1].at
	c.mu.Unlock()
	if want := s.Add(min(o.window/3, d.Sub(s)/3)); !nextAlarm.Equal(want) {
		t.Fatal("cadence ignored confirmed headroom")
	}
	s = s.Add(time.Second)
	ackSetTime(c, s)
	q.reply = nil
	if err := o.renew(); err != nil {
		t.Fatal(err)
	}
	if want := s.Add(o.window).Sub(e); q.deltas[1] != want {
		t.Fatalf("next deficit=%s, want %s", q.deltas[1], want)
	}
	o.StopMaintenance()
	c.advance(o.Deadline().Sub(c.Now()))
	if o.CanSettle() || o.Context().Err() == nil {
		t.Fatal("confirmed expiry did not revoke authority")
	}
}
func TestSchedulerLeaseRenewal_RequestStartConsumesLatency(t *testing.T) {
	for _, latency := range []time.Duration{0, time.Second} {
		t.Run(latency.String(), func(t *testing.T) {
			o, c, q := newAcknowledgmentOwner(t, 9*time.Second, time.Minute)
			s := c.Now().Add(3 * time.Second)
			ackSetTime(c, s)
			e := s.Add(o.window + min(o.window/100, 100*time.Millisecond))
			q.reply = func(context.Context, time.Time) (time.Time, error) { ackSetTime(c, s.Add(latency)); return e, nil }
			if err := o.renew(); err != nil {
				t.Fatal(err)
			}
			want := acknowledgedDeadline(e, s, o.window)
			if !o.Deadline().Equal(want) || o.Deadline().After(s.Add(o.window-min((e.Sub(s)-o.window/100)/100, 100*time.Millisecond))) {
				t.Fatal("latency or tolerance added authority")
			}
		})
	}
}
func TestSchedulerLeaseRenewal_AcknowledgmentRejections(t *testing.T) {
	for _, kind := range []string{"zero", "backwards", "no advance", "oversized", "past cap", "overflow", "late completion"} {
		t.Run(kind, func(t *testing.T) {
			cap := 12 * time.Second
			if kind == "oversized" {
				cap = time.Minute
			}
			o, c, q := newAcknowledgmentOwner(t, 9*time.Second, cap)
			s := c.Now().Add(3 * time.Second)
			ackSetTime(c, s)
			old := o.expiry
			oldD := o.Deadline()
			q.reply = func(context.Context, time.Time) (time.Time, error) {
				switch kind {
				case "zero":
					return time.Time{}, nil
				case "backwards":
					return old.Add(-time.Nanosecond), nil
				case "no advance":
					return old, nil
				case "oversized":
					return s.Add(o.window + o.window/100 + time.Nanosecond), nil
				case "past cap":
					return o.bound.Add(time.Nanosecond), nil
				case "overflow":
					return s.AddDate(1000, 0, 0), nil
				case "late completion":
					ackSetTime(c, oldD)
				}
				return s.Add(o.window), nil
			}
			if err := o.renew(); err == nil || o.Context().Err() == nil || o.CanSettle() {
				t.Fatal("invalid/late acknowledgment retained authority")
			}
			if !o.expiry.Equal(old) {
				t.Fatal("invalid reply replaced confirmed expiry")
			}
		})
	}
}
func TestSchedulerLeaseRenewal_AcknowledgmentBoundaries(t *testing.T) {
	for _, kind := range []string{"horizon tolerance", "cap equality", "rolling past shortened cap"} {
		t.Run(kind, func(t *testing.T) {
			o, c, q := newAcknowledgmentOwner(t, 9*time.Second, 20*time.Second)
			s := c.Now().Add(3 * time.Second)
			e := s.Add(o.window + o.window/100)
			if kind != "horizon tolerance" {
				s = o.bound.Add(-5 * time.Second)
				e = o.bound
			}
			// Keep the previous grant live while moving the request near the cap.
			if kind != "horizon tolerance" {
				ackSetTime(c, c.Now().Add(6*time.Second))
				if err := o.renew(); err != nil {
					t.Fatal(err)
				}
				ackSetTime(c, c.Now().Add(3*time.Second))
				if err := o.renew(); err != nil {
					t.Fatal(err)
				}
				s = o.bound.Add(-3 * time.Second)
			}
			ackSetTime(c, s)
			q.reply = func(context.Context, time.Time) (time.Time, error) {
				if kind == "rolling past shortened cap" {
					return s.Add(o.window), nil
				}
				return e, nil
			}
			err := o.renew()
			if kind == "rolling past shortened cap" {
				if err == nil {
					t.Fatal("rolling provider stretched past cap")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !o.expiry.Equal(e) {
				t.Fatal("boundary expiry not adopted")
			}
		})
	}
}
func TestSchedulerLeaseRenewal_AdditiveClockOffsetIsUndetectable(t *testing.T) {
	const offset = time.Second
	o, c, _ := newAcknowledgmentOwner(t, 5*time.Minute+offset, 10*time.Minute)
	ackSetTime(c, c.Now().Add(time.Minute))
	if err := o.renew(); err != nil {
		t.Fatal(err)
	}
	o.StopMaintenance()
	actualExpiry := o.expiry.Add(-offset)
	if !o.Deadline().After(actualExpiry) {
		t.Fatal("characterization lost: additive reply hides unsupported clock offset")
	}
}
func TestSchedulerLeaseRenewal_SharedClockBoundSafety(t *testing.T) {
	for _, offset := range []time.Duration{0, 100 * time.Millisecond, -100 * time.Millisecond} {
		t.Run(offset.String(), func(t *testing.T) {
			o, c, _ := newAcknowledgmentOwner(t, 5*time.Minute+offset, 10*time.Minute)
			if want := acknowledgedDeadline(o.expiry, c.Now(), o.window); !o.Deadline().Equal(want) {
				t.Fatal("initial deadline did not reserve tolerance and margin")
			}
			if o.Deadline().After(o.expiry.Add(-offset)) {
				t.Fatal("initial authority outlives provider")
			}
			ackSetTime(c, c.Now().Add(time.Minute))
			if err := o.renew(); err != nil {
				t.Fatal(err)
			}
			if o.Deadline().After(o.expiry.Add(-offset)) {
				t.Fatal("renewed authority outlives provider")
			}
			o.StopMaintenance()
			c.advance(o.Deadline().Sub(c.Now()))
			if o.CanSettle() {
				t.Fatal("authority survived provider expiry bound")
			}
		})
	}
}
func TestSchedulerLeaseRenewal_CompletionAndAcceptanceTimes(t *testing.T) {
	o, c, q := newAcknowledgmentOwner(t, 9*time.Second, time.Minute)
	old := o.expiry
	oldD := o.Deadline()
	ackSetTime(c, c.Now().Add(3*time.Second))
	entered, release := make(chan struct{}), make(chan struct{})
	var returned atomic.Bool
	captured := make(chan time.Time, 1)
	o.now = func() time.Time {
		at := c.Now()
		if returned.CompareAndSwap(true, false) {
			captured <- at
		}
		return at
	}
	q.reply = func(_ context.Context, e time.Time) (time.Time, error) {
		close(entered)
		<-release
		returned.Store(true)
		return e, nil
	}
	result := make(chan error, 1)
	go func() { result <- o.renew() }()
	<-entered
	o.mu.Lock()
	close(release)
	select {
	case done := <-captured:
		if !done.Before(oldD) {
			o.mu.Unlock()
			t.Fatal("fixture did not complete promptly")
		}
	case <-time.After(2 * time.Second):
		o.mu.Unlock()
		<-result
		t.Fatal("host completion time was not captured before owner lock")
	}
	ackSetTime(c, oldD)
	o.mu.Unlock()
	if err := <-result; err == nil {
		t.Fatal("timely completion hid late owner-lock acceptance")
	}
	var refusal *RenewalAckRefusal
	if !errors.As(context.Cause(o.Context()), &refusal) || refusal.Bound != RenewalAckLate || refusal.Limit != "renewal deadline" {
		t.Fatalf("late owner-lock acceptance lost its typed bound: %v", context.Cause(o.Context()))
	}
	if !o.expiry.Equal(old) || o.CanSettle() {
		t.Fatal("late acceptance revived confirmed authority")
	}
}
