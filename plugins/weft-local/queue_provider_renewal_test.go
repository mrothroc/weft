package weftlocal

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/queuecontract"
)

func TestSDLCQueueProvider_ExtendExpiredCannotResurrect(t *testing.T) {
	for _, reapFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "expiry first", true: "reaper first"}[reapFirst], func(t *testing.T) {
			f := durableQueue(t, time.Hour)
			f.task(t, "expiry", "high")
			w := f.lease(t)
			f.clock.Set(w.ExpiresAt)
			if reapFirst {
				if _, e := f.p.ReapExpiredLeases(t.Context()); e != nil {
					t.Fatal(e)
				}
			}
			if _, e := f.p.Extend(queuecontract.WithAcquisition(t.Context(), w), w.LeaseToken, time.Second); !queueFence(e) {
				t.Fatalf("expired acquisition resurrected: %v", e)
			}
		})
	}
	f := durableQueue(t, time.Hour)
	f.task(t, "cancel", "high")
	w := f.lease(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := f.p.Extend(ctx, w.LeaseToken, time.Second); !errors.Is(e, context.Canceled) {
		t.Fatal("cancelled admission changed acquisition", e)
	}
}
func TestSDLCQueueProvider_ExtendExpiredRejectsNonPositive(t *testing.T) {
	for _, by := range []time.Duration{0, -time.Second} {
		t.Run(by.String(), func(t *testing.T) {
			f := durableQueue(t, time.Hour)
			f.task(t, "nonpositive", "high")
			w := f.lease(t)
			f.clock.Set(w.ExpiresAt)
			if expiry, e := f.p.Extend(t.Context(), w.LeaseToken, by); e == nil || !expiry.IsZero() {
				t.Fatal("expired nonpositive extension admitted", expiry, e)
			}
			f.p.mu.Lock()
			defer f.p.mu.Unlock()
			if !f.p.leases[w.LeaseToken].expiresAt.Equal(w.ExpiresAt) {
				t.Fatal("refused extension changed deadline")
			}
		})
	}
}
