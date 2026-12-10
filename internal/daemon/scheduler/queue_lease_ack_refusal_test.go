package scheduler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSchedulerLeaseRenewal_TypedAcknowledgmentRefusal(t *testing.T) {
	for _, tc := range []struct{ name, bound string }{
		{"zero", "non_finite_expiry"},
		{"nonfinite", "non_finite_expiry"},
		{"backwards", "not_advancing"},
		{"before request start", "not_advancing"},
		{"no advance", "not_advancing"},
		{"horizon", "past_horizon"},
		{"cap", "past_attempt_cap"},
		{"late", "late"},
		{"late confirmed expiry", "late"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lifetime := time.Minute
			if tc.name == "cap" {
				lifetime = 12 * time.Second
			}
			o, c, q := newAcknowledgmentOwner(t, 9*time.Second, lifetime)
			confirmed, previous := o.expiry, o.Deadline()
			start := c.Now().Add(3 * time.Second)
			ackSetTime(c, start)
			q.reply = func(_ context.Context, expected time.Time) (time.Time, error) {
				switch tc.name {
				case "zero":
					return time.Time{}, nil
				case "nonfinite":
					return start.AddDate(1000, 0, 0), nil
				case "backwards":
					return confirmed.Add(-time.Nanosecond), nil
				case "before request start":
					return start.Add(-time.Second), nil
				case "no advance":
					return confirmed, nil
				case "horizon":
					return expected.Add(o.tolerance + time.Nanosecond), nil
				case "cap":
					return o.bound.Add(time.Nanosecond), nil
				case "late":
					ackSetTime(c, previous)
				case "late confirmed expiry":
					ackSetTime(c, confirmed)
				}
				return expected, nil
			}
			err := o.renew()
			var refusal *RenewalAckRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("renewal refusal is not typed: %v", err)
			}
			if got := string(refusal.Bound); got != tc.bound {
				t.Fatalf("bound = %q, want %q", got, tc.bound)
			}
			if tc.name == "late" && refusal.Limit != "renewal deadline" {
				t.Fatalf("late limit = %q, want renewal deadline", refusal.Limit)
			}
			if tc.name == "late confirmed expiry" && refusal.Limit != "confirmed expiry" {
				t.Fatalf("late limit = %q, want confirmed expiry", refusal.Limit)
			}
			var cause *RenewalAckRefusal
			if !errors.As(context.Cause(o.Context()), &cause) || cause != refusal {
				t.Fatal("loss cancellation did not preserve refusal chain")
			}
			if !strings.HasPrefix(err.Error(), "scheduler queue lease lost:") || o.CanSettle() {
				t.Fatal("refusal changed loss handling")
			}
			if tc.name == "horizon" && (!strings.Contains(err.Error(), "provider clock may be ahead of the host") || !strings.Contains(err.Error(), "shared-clock precondition")) {
				t.Fatalf("missing clock diagnostic: %v", err)
			}
		})
	}
}
