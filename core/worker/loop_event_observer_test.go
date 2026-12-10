//go:build unix

package worker

import (
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestWorkerLoopForwardsRunEventObserver(t *testing.T) {
	f := newTrustWorkspace(t, false)
	f.lease.Workflow = nil
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Contract.GateNames = []string{"inspect"}
	b := &poolEffectBackend{lease: f.lease, polled: make(chan struct{})}
	var mu sync.Mutex
	var spies []*runOnceSinkSpy
	runPoolEffects(t, b, f.provider, &trustEngine{}, approvingGates(), func(loop *WorkerLoop) {
		// The missing optional forward must fail through the real execution,
		// rather than preventing this pre-change control from compiling.
		if configurable, ok := any(loop).(interface {
			SetRunEventObserver(func(executor.EventSink) executor.EventSink)
		}); ok {
			configurable.SetRunEventObserver(func(base executor.EventSink) executor.EventSink {
				spy := &runOnceSinkSpy{base: base}
				mu.Lock()
				spies = append(spies, spy)
				mu.Unlock()
				return spy
			})
		}
	})
	b.mu.Lock()
	completed := len(b.results)
	b.mu.Unlock()
	if completed != 1 {
		t.Fatalf("physical Complete calls=%d, want 1", completed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(spies) != 1 {
		t.Fatalf("observer installations=%d, want 1 after physical Complete", len(spies))
	}
	terminal := 0
	var prior uint64
	for _, e := range spies[0].snapshot() {
		if e.Durability == "required" {
			if e.Sequence <= prior {
				t.Fatalf("required sequence=%d after %d", e.Sequence, prior)
			}
			prior = e.Sequence
		}
		if e.Kind == "terminal_outcome" {
			terminal++
		}
	}
	if terminal != 1 {
		t.Fatalf("observed terminal submissions=%d, want 1", terminal)
	}
}
