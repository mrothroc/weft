package worker

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestRenewalPostReplyRechecksAcceptedState(t *testing.T) {
	for _, state := range []string{"healthy", "accepted", "retired"} {
		t.Run(state, func(t *testing.T) {
			h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
			defer h.Retire()
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			now := time.Now()
			c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				close(entered)
				<-release
				return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
			}), time.Second)
			defer c.stop()
			c.now = func() time.Time { return now }
			c.validity = time.Minute
			oldDeadline := now.Add(30 * time.Second)
			c.deadline, h.authorityDeadline = oldDeadline, oldDeadline
			var scheduled atomic.Int32
			c.schedule = func(time.Duration, func()) renewalTimer {
				scheduled.Add(1)
				return renewalManualTimer{}
			}
			done := make(chan error, 1)
			go func() { done <- c.renew(false, false) }()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("renewal provider was not reached")
			}

			// This controller seam deliberately exposes the post-RPC check without
			// joining the pending attempt or cancelling its RPC context. It does
			// not model normal terminal readiness, which joins that attempt first.
			h.mu.Lock()
			switch state {
			case "accepted":
				h.state = leaseSettling
			case "retired":
				h.state = leaseRetired
			}
			h.mu.Unlock()
			if state == "accepted" {
				if err := h.ConfirmTerminal(); err != nil {
					t.Fatal(err)
				}
			}
			unblock()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("discarded valid reply produced an error: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("renewal did not finish after provider release")
			}
			c.mu.Lock()
			deadline, epoch := c.deadline, c.epoch
			c.mu.Unlock()
			h.mu.Lock()
			authority := h.authorityDeadline
			h.mu.Unlock()
			if state == "healthy" {
				if scheduled.Load() != 1 || epoch != 1 || deadline.Equal(oldDeadline) || !authority.Equal(deadline) {
					t.Fatalf("healthy reply did not admit authority/watchdog: scheduled=%d epoch=%d deadline=%v authority=%v", scheduled.Load(), epoch, deadline, authority)
				}
			} else if scheduled.Load() != 0 || epoch != 0 || !deadline.Equal(oldDeadline) || !authority.Equal(oldDeadline) {
				t.Fatalf("%s outcome reopened renewal admission: scheduled=%d epoch=%d deadline=%v authority=%v", state, scheduled.Load(), epoch, deadline, authority)
			}
			if h.LossError() != nil {
				t.Fatal("late valid renewal reply fabricated loss")
			}
		})
	}
}
