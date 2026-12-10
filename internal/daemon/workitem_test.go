package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func newFakeLease(key, token string, expiresAt time.Time) WorkLease {
	return WorkLease{
		LeaseToken: token,
		Item: WorkItem{
			Key:      key,
			Kind:     "fixture.unit",
			Priority: 2,
			Payload:  json.RawMessage(`{"id":"` + key + `"}`),
		},
		ExpiresAt: expiresAt,
		Attempt:   1,
	}
}

func TestWorkItemQueue_LeaseHappyPath(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	queue := newTestQueue(testQueueConfig{
		LeaseFn: func(ctx context.Context, window FrontierWindow) (WorkLease, error) {
			if err := ctx.Err(); err != nil {
				return WorkLease{}, err
			}
			if len(window.IDs) != 1 || window.IDs[0] != "unit-1" {
				t.Fatalf("window = %#v", window)
			}
			return newFakeLease("unit-1", "lease-1", deadline), nil
		},
	})

	lease, err := queue.Lease(context.Background(), FrontierWindow{IDs: []string{"unit-1"}})
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if lease.LeaseToken != "lease-1" || lease.Item.Key != "unit-1" || !lease.ExpiresAt.Equal(deadline) {
		t.Fatalf("lease = %#v", lease)
	}
}

func TestWorkItemQueue_LeaseExhausted(t *testing.T) {
	queue := newTestQueue(testQueueConfig{
		LeaseFn: func(context.Context, FrontierWindow) (WorkLease, error) {
			return WorkLease{}, ErrNoWork
		},
	})

	if _, err := queue.Lease(context.Background(), FrontierWindow{}); !errors.Is(err, ErrNoWork) {
		t.Fatalf("Lease err = %v", err)
	}
}

func TestWorkItemQueue_LeaseConflict(t *testing.T) {
	var active string
	queue := newTestQueue(testQueueConfig{
		LeaseFn: func(_ context.Context, window FrontierWindow) (WorkLease, error) {
			key := window.IDs[0]
			if active == key {
				return WorkLease{}, ErrLeaseConflict
			}
			active = key
			return newFakeLease(key, "lease-1", time.Now().Add(time.Minute)), nil
		},
	})

	if _, err := queue.Lease(context.Background(), FrontierWindow{IDs: []string{"unit-1"}}); err != nil {
		t.Fatalf("first Lease: %v", err)
	}
	if _, err := queue.Lease(context.Background(), FrontierWindow{IDs: []string{"unit-1"}}); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("second Lease err = %v", err)
	}
}

func TestWorkItemQueue_LeaseCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	queue := newTestQueue(testQueueConfig{
		LeaseFn: func(ctx context.Context, _ FrontierWindow) (WorkLease, error) {
			if err := ctx.Err(); err != nil {
				return WorkLease{}, err
			}
			return newFakeLease("unit-1", "lease-1", time.Now().Add(time.Minute)), nil
		},
	})

	if _, err := queue.Lease(ctx, FrontierWindow{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Lease err = %v", err)
	}
}

func TestWorkItemQueue_AckHappyPath(t *testing.T) {
	live := map[string]bool{"lease-1": true}
	queue := newTestQueue(testQueueConfig{
		AckFn: func(ctx context.Context, call queueCall) error {
			leaseToken := call.Token
			if err := ctx.Err(); err != nil {
				return err
			}
			if !live[leaseToken] {
				return ErrLeaseUnknown
			}
			delete(live, leaseToken)
			return nil
		},
	})

	if err := queue.Ack(context.Background(), "lease-1"); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	if err := queue.Ack(context.Background(), "lease-1"); !errors.Is(err, ErrLeaseUnknown) {
		t.Fatalf("second Ack err = %v", err)
	}
}

func TestWorkItemQueue_FailHappyPath(t *testing.T) {
	live := map[string]bool{"lease-1": true}
	var gotReason string
	queue := newTestQueue(testQueueConfig{
		FailFn: func(ctx context.Context, call queueCall) error {
			leaseToken, reason := call.Token, call.Reason
			if err := ctx.Err(); err != nil {
				return err
			}
			if !live[leaseToken] {
				return ErrLeaseUnknown
			}
			delete(live, leaseToken)
			gotReason = reason
			return nil
		},
	})

	if err := queue.Fail(context.Background(), "lease-1", "engine stopped"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	if gotReason != "engine stopped" {
		t.Fatalf("reason = %q", gotReason)
	}
	if err := queue.Fail(context.Background(), "lease-1", "again"); !errors.Is(err, ErrLeaseUnknown) {
		t.Fatalf("second Fail err = %v", err)
	}
}

func TestWorkItemQueue_ExtendReturnsLaterDeadline(t *testing.T) {
	deadline := time.Now()
	live := map[string]time.Time{"lease-1": deadline}
	queue := newTestQueue(testQueueConfig{
		ExtendFn: func(ctx context.Context, leaseToken string, by time.Duration) (time.Time, error) {
			if err := ctx.Err(); err != nil {
				return time.Time{}, err
			}
			current, ok := live[leaseToken]
			if !ok {
				return time.Time{}, ErrLeaseUnknown
			}
			next := current.Add(by)
			live[leaseToken] = next
			return next, nil
		},
	})

	next, err := queue.Extend(context.Background(), "lease-1", 30*time.Second)
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if !next.After(deadline) {
		t.Fatalf("next = %s, deadline = %s", next, deadline)
	}
	if _, err := queue.Extend(context.Background(), "bogus", time.Second); !errors.Is(err, ErrLeaseUnknown) {
		t.Fatalf("bogus Extend err = %v", err)
	}
}

func TestWorkItemQueue_FrontierWindowEmptyScopeAllowed(t *testing.T) {
	queue := newTestQueue(testQueueConfig{
		LeaseFn: func(ctx context.Context, window FrontierWindow) (WorkLease, error) {
			if err := ctx.Err(); err != nil {
				return WorkLease{}, err
			}
			if window.IDs != nil {
				t.Fatalf("window = %#v", window)
			}
			return newFakeLease("unit-1", "lease-1", time.Now().Add(time.Minute)), nil
		},
	})

	if _, err := queue.Lease(context.Background(), FrontierWindow{}); err != nil {
		t.Fatalf("Lease: %v", err)
	}
}
