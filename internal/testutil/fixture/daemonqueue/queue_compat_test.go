package daemonqueue_test

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/internal/testutil/fixture/daemonqueue"
)

func TestDaemonQueueAdapter_LeaseAckRoundtrip(t *testing.T) {
	alpha := fixture.NewWidget("w-alpha", "Alpha", "green")
	beta := fixture.NewWidget("w-beta", "Beta", "blue")
	provider := fixture.NewQueueProvider(alpha, beta)
	queue := daemonqueue.New(provider)

	lease, err := queue.Lease(context.Background(), daemon.FrontierWindow{})
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if lease.Item.Key != alpha.ID || lease.Item.Kind != fixture.EntityKindWidget {
		t.Fatalf("lease = %#v", lease)
	}
	if err := queue.Ack(context.Background(), lease.LeaseToken); err != nil {
		t.Fatalf("Ack: %v", err)
	}

	done, ok := provider.Done(alpha.ID)
	if !ok {
		t.Fatalf("missing done item")
	}
	if done.Widget.ID != alpha.ID {
		t.Fatalf("done = %#v", done)
	}
	if _, ok := provider.Done(beta.ID); ok {
		t.Fatalf("unexpected done item")
	}
}

func TestDaemonQueueAdapter_ExtendReturnsLaterDeadline(t *testing.T) {
	provider := fixture.NewQueueProvider(fixture.NewWidget("w-alpha", "Alpha", "green"))
	queue := daemonqueue.New(provider)

	lease, err := queue.Lease(context.Background(), daemon.FrontierWindow{})
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	next, err := queue.Extend(context.Background(), lease.LeaseToken, 30*time.Second)
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if !next.After(lease.ExpiresAt) {
		t.Fatalf("next = %s, expires = %s", next, lease.ExpiresAt)
	}
}
