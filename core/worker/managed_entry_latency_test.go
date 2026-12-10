package worker

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestManagedEntryDoesNotWaitForHeartbeatRetry(t *testing.T) {
	const (
		peers           = 8
		providerLatency = 20 * time.Millisecond
	)
	firstHeartbeats := make(chan struct{}, peers)
	releaseHeartbeats := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseHeartbeats) })
	defer release()
	var handles []*LeaseHandle
	var calls []*atomic.Int32
	var entriesQueued []<-chan struct{}
	for i := range peers {
		h := newLeaseHandle(t.Context(), executor.LeaseBinding{Lease: executor.LeaseRef{Token: strconv.Itoa(i), Generation: "1"}}, nil, nil)
		defer h.Retire()
		count := new(atomic.Int32)
		provider := renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
			if count.Add(1) == 2 {
				firstHeartbeats <- struct{}{}
				<-releaseHeartbeats
				binding, _ := executor.LeaseBindingFromContext(ctx)
				return LeaseRenewal{}, &executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "renewal_update"}
			}
			time.Sleep(providerLatency)
			now := time.Now()
			return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
		})
		if err := startRunLeaseRenewal(h, provider, time.Minute, 250*time.Millisecond, nil); err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
		calls = append(calls, count)
		entriesQueued = append(entriesQueued, h.renewal.entryRequested)
	}

	var outstanding sync.WaitGroup
	for _, h := range handles {
		outstanding.Go(func() {
			if err := signalRunLeaseRenewal(h, nil); err != nil {
				t.Error(err)
			}
		})
	}
	for range peers {
		<-firstHeartbeats
	}

	start := time.Now()
	for _, h := range handles {
		outstanding.Go(func() {
			if err := h.confirmManagedEntry(h.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	for i, queued := range entriesQueued {
		waitRenewalSignal(t, queued, "managed entry did not queue behind the in-flight heartbeat")
		if got := calls[i].Load(); got != 2 {
			t.Errorf("entry overlapped a physical heartbeat: calls = %d, want 2", got)
		}
	}
	release()
	outstanding.Wait()
	for _, count := range calls {
		if got := count.Load(); got != 3 {
			t.Errorf("renewal calls = %d after %v, want bootstrap, transient heartbeat, and one fresh entry round trip", got, time.Since(start))
		}
	}
}
