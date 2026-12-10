package cliartifact

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDriverProofCache(t *testing.T) {
	t.Run("uncacheable_native_identity", func(t *testing.T) {
		if stamp, err := proofStampFailure(errUncacheableIdentity); err != nil || stamp != "" {
			t.Fatalf("driver_cache_refused: unsupported identity did not retain full verification: %q %v", stamp, err)
		}
		denied := errors.New("read refused")
		if _, err := proofStampFailure(denied); !errors.Is(err, denied) {
			t.Fatal("driver_cache_refused: real I/O refusal swallowed")
		}
	})
	t.Run("empty_proof_not_cached", func(t *testing.T) {
		if proofStampMatches("", "", nil) {
			t.Fatal("driver_cache_refused: unavailable identity accepted as hit")
		}
	})

	t.Run("repeat_counts", func(t *testing.T) {
		var cache driverProofCache
		var calls atomic.Int32
		prove := func() (string, error) { calls.Add(1); return "driver", nil }
		for range 8 {
			if _, err := cache.acquire(t.Context(), "key", func(string) bool { return true }, prove); err != nil {
				t.Fatal(err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("driver_cache_refused: repeated proof count=%d want 1", calls.Load())
		}
	})
	t.Run("concurrent_first_callers", func(t *testing.T) {
		var cache driverProofCache
		var calls atomic.Int32
		start, entered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once sync.Once
		before := proofMetrics.keyWaits.Load()
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				<-start
				_, err := cache.acquire(t.Context(), "key", func(string) bool { return true }, func() (string, error) {
					calls.Add(1)
					once.Do(func() { close(entered) })
					<-release
					return "driver", nil
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		<-entered
		deadline := time.NewTimer(2 * time.Second)
		ticker := time.NewTicker(time.Millisecond)
		waiting := true
		for waiting {
			select {
			case <-ticker.C:
				waiting = proofMetrics.keyWaits.Load()-before < 7
			case <-deadline.C:
				waiting = false
			}
		}
		ticker.Stop()
		deadline.Stop()
		close(release)
		wg.Wait()
		if proofMetrics.keyWaits.Load()-before != 7 {
			t.Fatalf("driver_cache_refused: same-key callers did not wait on one proof: calls=%d waits=%d", calls.Load(), proofMetrics.keyWaits.Load()-before)
		}
		t.Logf("CONTENTION callers=8 proofs=%d key_waits=%d cumulative_key_wait_ns=%d", calls.Load(), proofMetrics.keyWaits.Load()-before, proofMetrics.keyWaitNanos.Load())
		if calls.Load() != 1 {
			t.Fatalf("driver_cache_refused: concurrent proof count=%d want 1", calls.Load())
		}
	})
	t.Run("unrelated_key_does_not_block_hit", func(t *testing.T) {
		var cache driverProofCache
		fresh := func(string) bool { return true }
		if _, err := cache.acquire(t.Context(), "ready", fresh, func() (string, error) { return "driver", nil }); err != nil {
			t.Fatal(err)
		}
		entered, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(joined)
			_, _ = cache.acquire(t.Context(), "compile", fresh, func() (string, error) { close(entered); <-release; return "other", nil })
		}()
		defer func() { close(release); <-joined }()
		<-entered
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		path, err := cache.acquire(ctx, "ready", fresh, func() (string, error) { return "", errors.New("reproved ready key") })
		if err != nil || path != "driver" {
			t.Fatalf("driver_cache_refused: ready hit blocked/reproved: %q %v", path, err)
		}
	})
	t.Run("changed_identity_reproves", func(t *testing.T) {
		var cache driverProofCache
		calls := 0
		unchanged := true
		prove := func() (string, error) { calls++; return "driver", nil }
		for range 2 {
			if _, err := cache.acquire(t.Context(), "key", func(string) bool { return unchanged }, prove); err != nil {
				t.Fatal(err)
			}
		}
		unchanged = false
		if _, err := cache.acquire(t.Context(), "key", func(string) bool { return unchanged }, prove); err != nil {
			t.Fatal(err)
		}
		if calls != 2 {
			t.Fatalf("driver_cache_refused: identity proofs=%d want 2", calls)
		}
	})
	t.Run("failed_verification_retried", func(t *testing.T) {
		var cache driverProofCache
		failure := errors.New("verification failed")
		calls := 0
		prove := func() (string, error) {
			calls++
			if calls == 1 {
				return "", failure
			}
			return "driver", nil
		}
		if _, err := cache.acquire(t.Context(), "key", func(string) bool { return true }, prove); !errors.Is(err, failure) {
			t.Fatal("driver_cache_refused: lost verification failure", err)
		}
		for range 2 {
			if _, err := cache.acquire(t.Context(), "key", func(string) bool { return true }, prove); err != nil {
				t.Fatal(err)
			}
		}
		if calls != 2 {
			t.Fatalf("driver_cache_refused: retry count=%d want 2", calls)
		}
	})
}

func TestDriverProofWaiterRechecks(t *testing.T) {
	var cache driverProofCache
	var calls, checks atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	prove := func() (string, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			return "old", nil
		}
		return "new", nil
	}
	fresh := func(string) bool { return checks.Add(1) > 1 }
	owner, waiter := make(chan string, 1), make(chan string, 1)
	go func() {
		p, e := cache.acquire(t.Context(), "key", fresh, prove)
		if e != nil {
			t.Error(e)
		}
		owner <- p
	}()
	<-entered
	before := proofMetrics.keyWaits.Load()
	go func() {
		p, e := cache.acquire(t.Context(), "key", fresh, prove)
		if e != nil {
			t.Error(e)
		}
		waiter <- p
	}()
	deadline := time.NewTimer(time.Second)
	tick := time.NewTicker(time.Millisecond)
	waiting := true
	for waiting {
		select {
		case <-tick.C:
			waiting = proofMetrics.keyWaits.Load() == before
		case <-deadline.C:
			waiting = false
		}
	}
	tick.Stop()
	deadline.Stop()
	close(release)
	<-owner
	got := <-waiter
	if got != "new" || calls.Load() != 2 {
		t.Fatalf("driver_cache_refused: waiter used stale publication: %q proofs=%d", got, calls.Load())
	}
}
