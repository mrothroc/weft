package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// This test-only error carries the proposed neutral classification contract
// through existing error APIs; it needs no not-yet-implemented production type.
// A provider-specific driver code never enters the worker classification.
type renewalAttemptFault struct {
	binding  executor.LeaseBinding
	category string
	cause    error
}

func (e *renewalAttemptFault) Error() string                                  { return "transient renewal attempt: " + e.category }
func (e *renewalAttemptFault) Unwrap() error                                  { return e.cause }
func (e *renewalAttemptFault) RenewalTransientCategory() string               { return e.category }
func (e *renewalAttemptFault) RenewalTransientPhase() string                  { return "renewal_update" }
func (e *renewalAttemptFault) RenewalTransientBinding() executor.LeaseBinding { return e.binding }

func TestRenewalTransientAttemptRetriedWithinConfirmedAuthority(t *testing.T) {
	for _, category := range []string{"deadline_exceeded", "store_busy"} {
		t.Run(category, func(t *testing.T) {
			var calls atomic.Int32
			var c *renewalController
			var clock *initialRenewalClock
			provider := renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				n := calls.Add(1)
				if n == 2 {
					cause := error(context.DeadlineExceeded)
					if category == "store_busy" {
						cause = errors.New("test store contention")
					}
					return LeaseRenewal{}, &renewalAttemptFault{binding: c.handle.binding, category: category, cause: cause}
				}
				at := clock.now()
				return LeaseRenewal{Lease: ref, ServerTime: at, ExpiresAt: at.Add(5 * time.Second)}, nil
			})
			c, clock = initialRenewalController(t, 200*time.Millisecond, provider)
			if err := c.admit(5*time.Second, false); err != nil {
				t.Fatal(err)
			}
			before := c.epoch
			if err := c.renew(false, false); err != nil {
				t.Errorf("transient %s revoked a still-confirmed grant instead of retrying: %v", category, err)
			}
			if calls.Load() != 3 {
				t.Errorf("renewal attempt was not retried exactly once: calls=%d want=3", calls.Load())
			}
			if c.epoch != before+1 {
				t.Errorf("only a usable retried acknowledgment may advance epoch: got=%d want=%d", c.epoch, before+1)
			}
			if err := c.handle.LossError(); err != nil {
				t.Errorf("retried transient attempt became LEASE_LOST while confirmed TTL remained: %v", err)
			}
		})
	}
}
func TestRenewalDefiniteLossAfterTransientAttempt(t *testing.T) {
	var calls atomic.Int32
	var c *renewalController
	var clock *initialRenewalClock
	provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		switch calls.Add(1) {
		case 1:
			at := clock.now()
			return LeaseRenewal{Lease: ref, ServerTime: at, ExpiresAt: at.Add(5 * time.Second)}, nil
		case 2:
			return LeaseRenewal{}, &renewalAttemptFault{binding: c.handle.binding, category: "store_busy", cause: errors.New("test contention")}
		default:
			b := c.handle.binding
			return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{Lease: b.Lease, ExecutionID: b.ExecutionID, TaskID: b.TaskID, Reason: executor.LeaseLossNotFound}}
		}
	})
	c, clock = initialRenewalController(t, 200*time.Millisecond, provider)
	if err := c.admit(5*time.Second, false); err != nil {
		t.Fatal(err)
	}
	err := c.renew(false, false)
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossNotFound {
		t.Errorf("definite authority disappearance after transient attempt did not preserve not_found: %v", err)
	}
	if calls.Load() != 3 {
		t.Errorf("expected transient retry followed by one definite refusal: calls=%d", calls.Load())
	}
	if c.handle.Context().Err() == nil {
		t.Error("definite authority loss failed to cancel execution")
	}
	beforeLossRetry := calls.Load()
	_ = c.renew(false, false)
	if calls.Load() != beforeLossRetry {
		t.Error("renewal was retried after definite authority loss")
	}
}
func TestRenewalNoRetryAfterConfirmedExpiryOrLoss(t *testing.T) {
	for _, reason := range []string{"expiry", "loss"} {
		t.Run(reason, func(t *testing.T) {
			var calls atomic.Int32
			var clock *initialRenewalClock
			provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				calls.Add(1)
				at := clock.now()
				return LeaseRenewal{Lease: ref, ServerTime: at, ExpiresAt: at.Add(time.Second)}, nil
			})
			c, got := initialRenewalController(t, 100*time.Millisecond, provider)
			clock = got
			if err := c.admit(time.Second, false); err != nil {
				t.Fatal(err)
			}
			if reason == "expiry" {
				clock.advance(time.Second)
			} else {
				c.handle.Lose(executor.LeaseLossOwnerMismatch, errors.New("authority gone"))
			}
			if err := c.renew(false, false); !errors.Is(err, executor.ErrLeaseLost) {
				t.Errorf("renewal admitted after %s: %v", reason, err)
			}
			if calls.Load() != 1 {
				t.Errorf("provider retried after %s: calls=%d", reason, calls.Load())
			}
		})
	}
}
func TestRenewalTransientBootstrapNeverRetries(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "fresh"
		if resume {
			name = "resume"
		}
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			var c *renewalController
			provider := renewalFunc(func(context.Context, executor.LeaseRef) (LeaseRenewal, error) {
				calls.Add(1)
				return LeaseRenewal{}, &renewalAttemptFault{binding: c.handle.binding, category: "deadline_exceeded", cause: context.DeadlineExceeded}
			})
			c, _ = initialRenewalController(t, 100*time.Millisecond, provider)
			if err := c.admit(time.Second, resume); !errors.Is(err, executor.ErrLeaseLost) {
				t.Errorf("unconfirmed bootstrap admitted authority: %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("bootstrap without confirmed authority retried: calls=%d", calls.Load())
			}
			if c.handle.Active() {
				t.Error("failed bootstrap left effect admission open")
			}
		})
	}
}
