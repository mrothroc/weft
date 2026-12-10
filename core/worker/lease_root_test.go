package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
)

func TestLeaseRootOrdinaryAuthority(t *testing.T) {
	for _, event := range []string{"settle", "prepared", "loss", "abort", "retire", "expiry"} {
		t.Run(event, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := newLeaseHandle(ctx, executor.LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "synthetic", Generation: "1"}}, nil, nil)
			defer h.Retire()
			now := time.Now()
			h.authorityNow = func() time.Time { return now }
			h.authorityDeadline = now.Add(time.Minute)
			remaining, done, err := h.LeaseRootValidity()
			if err != nil || remaining != time.Minute {
				t.Fatalf("live authority: %s %v", remaining, err)
			}
			switch event {
			case "settle":
				if err := h.BeginSettling(); err != nil {
					t.Fatal(err)
				}
			case "prepared":
				_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(time.Second))
				if err != nil {
					t.Fatal(err)
				}
			case "loss":
				h.Lose(executor.LeaseLossOwnerMismatch, nil)
			case "abort":
				cancel()
			case "retire":
				h.Retire()
			case "expiry":
				now = h.authorityDeadline // No watchdog callback: Snapshot must enforce equality.
			}
			_, _, err = h.LeaseRootValidity()
			if err == nil {
				t.Fatal("closed ordinary authority still attests a root")
			}
			if event == "expiry" {
				if !errors.Is(err, coreplugin.ErrLeaseRootExpired) {
					t.Fatalf("want expiry: %v", err)
				}
				return
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("ordinary admission did not close")
			}
		})
	}
}

func TestLeaseRootAcknowledgedRenewal(t *testing.T) {
	var clock *initialRenewalClock
	c, fixtureClock := initialRenewalController(t, time.Second, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(10 * time.Second)}, nil
	}))
	clock = fixtureClock
	if err := c.admit(10*time.Second, false); err != nil {
		t.Fatal(err)
	}
	initial, _, err := c.handle.LeaseRootValidity()
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(5 * time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	renewed, _, err := c.handle.LeaseRootValidity()
	if err != nil || renewed != initial {
		t.Fatalf("accepted renewal not reflected: %s %v", renewed, err)
	}
	clock.advance(initial)
	if _, _, err := c.handle.LeaseRootValidity(); !errors.Is(err, coreplugin.ErrLeaseRootExpired) {
		t.Fatalf("expired renewed authority admitted: %v", err)
	}
}
