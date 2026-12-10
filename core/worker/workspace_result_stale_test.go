//go:build unix

package worker

import (
	"context"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

func TestWorkspaceResultStaleCutoffJoinsInFlightRecorder(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	initial, failed, parked, release := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	// Reuse an idempotent release so failures also join before fixture teardown.
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{
			Before: func(call workspacerecordfake.Call) context.Context {
				if call.Ordinal == 2 {
					ctx, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
					cancel()
					return ctx
				}
				if call.Ordinal == 3 {
					close(parked)
					<-release
				}
				return nil
			}, After: func(call workspacerecordfake.Call, _ error) {
				if call.Ordinal == 1 {
					close(initial)
				}
				if call.Ordinal == 2 {
					close(failed)
				}
			},
		}
	})
	scoped, p := scopeRunWorkspace(provider, h)
	defer func() { unblock(); _ = p.closeObservation() }()
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	<-initial
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	<-failed
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("failed attempt did not latch")
	}
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	<-parked
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	c.observer.mu.Lock()
	sub := c.observer.subscriptions[h.binding.Lease]
	working := sub.working
	c.observer.mu.Unlock()
	if !working {
		t.Fatal("stale cutoff lost the in-flight writer")
	}
	unblock()
	if err := join(); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.CaptureWorkspaceResult(h.Context(), ws, h.binding.Lease); err != nil {
		t.Fatal(err)
	}
	if p.provider.(*workspacerecordfake.Provider).MaximumConcurrent() != 1 {
		t.Fatal("overlapping repair writer")
	}
}
