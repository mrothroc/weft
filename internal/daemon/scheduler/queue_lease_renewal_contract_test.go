package scheduler

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/internal/testutil/fixture/daemonqueue"
)

func TestSchedulerLeaseRenewal_FixtureAdditiveAcknowledgment(t *testing.T) {
	provider := fixture.NewQueueProvider(fixture.NewWidget("fixture-claim", "renewal", "blue"))
	queue := daemonqueue.New(provider)
	lease, err := queue.Lease(t.Context(), queuecontract.FrontierWindow{})
	if err != nil {
		t.Fatal(err)
	}
	c := &leaseTestClock{now: time.Now()}
	o, err := NewQueueLeaseOwner(t.Context(), queue, lease, time.Hour, QueueLeaseOptions{Now: c.Now, AfterFunc: c.AfterFunc})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Retire()
	for i := 0; i < 3; i++ {
		ackSetTime(c, c.Now().Add(20*time.Second))
		s := c.Now()
		if err := o.renew(); err != nil {
			t.Fatal(err)
		}
		stored := provider.Deadline(lease.LeaseToken)
		if !o.expiry.Equal(stored) || !o.Deadline().Equal(acknowledgedDeadline(stored, s, o.window)) {
			t.Fatal("fixture adapter did not preserve confirmed provider authority")
		}
	}
	if err := queue.Ack(t.Context(), lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerLeaseRenewal_LateAcknowledgmentCannotRecover(t *testing.T) {
	for _, limit := range []string{"confirmed expiry", "confirmed deadline", "own deadline", "cutoff"} {
		t.Run(limit, func(t *testing.T) {
			o, c, q := newAcknowledgmentOwner(t, 9*time.Second, time.Minute)
			previous := o.expiry
			s := c.Now().Add(3 * time.Second)
			ackSetTime(c, s)
			e := s.Add(o.window)
			at := o.Deadline()
			switch limit {
			case "confirmed expiry":
				at = previous
			case "own deadline":
				at = acknowledgedDeadline(e, s, o.window)
			case "cutoff":
				at = o.bound
			}
			q.reply = func(_ context.Context, _ time.Time) (time.Time, error) { ackSetTime(c, at); return e, nil }
			err := o.renew()
			if limit != "cutoff" && err == nil {
				t.Fatal("late completion renewed authority")
			}
			if !o.expiry.Equal(previous) || !o.MaintenanceClosed() {
				t.Fatal("late completion changed grant or restarted maintenance")
			}
		})
	}
}
