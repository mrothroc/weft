package worker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// An unconfirmed hold must not spin once the run context ends or the lease is
// revoked: each wake-up stops retrying and discloses the unconfirmed hold.
func TestRetryWorkspaceRecoveryHoldStopsWhenAuthorityEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		revoke bool
	}{
		{name: "context_cancelled", cancel: true},
		{name: "lease_revoked", revoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			revoked := make(chan struct{})
			if tc.cancel {
				cancel()
			}
			if tc.revoke {
				close(revoked)
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			calls := 0
			done := make(chan struct{})
			go func() {
				defer close(done)
				retryWorkspaceRecoveryHold(ctx, log, func() (time.Duration, <-chan struct{}, error) {
					return time.Minute, revoked, nil
				}, func(context.Context) error {
					calls++
					return errors.New("transport interrupted")
				})
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("hold retry did not stop after its authority ended")
			}
			if calls != 1 {
				t.Fatalf("hold attempted %d times after authority ended, want 1", calls)
			}
			if !strings.Contains(logs.String(), "level=ERROR") {
				t.Fatalf("unconfirmed hold was not disclosed at error level:\n%s", logs.String())
			}
		})
	}
}
