package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrencyThrottle(t *testing.T) {
	t.Run("NewDefaults", func(t *testing.T) {
		th := NewThrottle(3, nil)
		if th.Available() != 3 {
			t.Errorf("expected 3 available, got %d", th.Available())
		}
	})

	t.Run("AcquireRelease", func(t *testing.T) {
		th := NewThrottle(2, nil)

		ctx := context.Background()
		if err := th.Acquire(ctx, ""); err != nil {
			t.Fatalf("first acquire failed: %v", err)
		}
		if th.Available() != 1 {
			t.Errorf("expected 1 available after first acquire, got %d", th.Available())
		}

		if err := th.Acquire(ctx, ""); err != nil {
			t.Fatalf("second acquire failed: %v", err)
		}
		if th.Available() != 0 {
			t.Errorf("expected 0 available after second acquire, got %d", th.Available())
		}

		th.Release("")
		if th.Available() != 1 {
			t.Errorf("expected 1 available after release, got %d", th.Available())
		}
	})

	t.Run("BlocksAtLimit", func(t *testing.T) {
		th := NewThrottle(1, nil)
		ctx := context.Background()

		if err := th.Acquire(ctx, ""); err != nil {
			t.Fatalf("acquire failed: %v", err)
		}

		ctx2, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()

		err := th.Acquire(ctx2, "")
		if err == nil {
			t.Fatal("expected acquire to block and fail on context deadline, but it succeeded")
		}
		if ctx2.Err() == nil {
			t.Fatal("expected context to be done")
		}
	})

	t.Run("UnblocksOnRelease", func(t *testing.T) {
		th := NewThrottle(1, nil)
		ctx := context.Background()

		if err := th.Acquire(ctx, ""); err != nil {
			t.Fatalf("acquire failed: %v", err)
		}

		done := make(chan struct{})
		go func() {
			if err := th.Acquire(ctx, ""); err != nil {
				t.Errorf("blocked acquire failed: %v", err)
			}
			close(done)
		}()

		time.Sleep(20 * time.Millisecond)
		th.Release("")

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("blocked acquire did not unblock after release within 1s")
		}
	})

	t.Run("ContextCancellation", func(t *testing.T) {
		th := NewThrottle(1, nil)
		ctx := context.Background()

		if err := th.Acquire(ctx, ""); err != nil {
			t.Fatalf("acquire failed: %v", err)
		}

		ctx2, cancel := context.WithCancel(ctx)

		errCh := make(chan error, 1)
		go func() {
			errCh <- th.Acquire(ctx2, "")
		}()

		time.Sleep(20 * time.Millisecond)
		cancel()

		select {
		case err := <-errCh:
			if err != context.Canceled {
				t.Errorf("expected context.Canceled, got %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("acquire did not return after context cancellation")
		}

		if th.Available() != 0 {
			t.Errorf("expected 0 available (original acquire still held), got %d", th.Available())
		}
	})

	t.Run("PerTypeLimits", func(t *testing.T) {
		th := NewThrottle(10, map[string]int{
			"fast": 2,
			"slow": 1,
		})

		ctx := context.Background()

		if err := th.Acquire(ctx, "fast"); err != nil {
			t.Fatalf("fast acquire 1 failed: %v", err)
		}
		if err := th.Acquire(ctx, "fast"); err != nil {
			t.Fatalf("fast acquire 2 failed: %v", err)
		}

		if th.AvailableForType("fast") != 0 {
			t.Errorf("expected 0 fast available, got %d", th.AvailableForType("fast"))
		}

		ctx2, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if err := th.Acquire(ctx2, "fast"); err == nil {
			t.Fatal("expected third fast acquire to block and timeout")
		}

		if err := th.Acquire(ctx, "slow"); err != nil {
			t.Fatalf("slow acquire failed: %v", err)
		}

		if th.Available() != 7 {
			t.Errorf("expected 7 global available, got %d", th.Available())
		}
	})

	t.Run("PerTypeRelease", func(t *testing.T) {
		th := NewThrottle(10, map[string]int{
			"worker": 1,
		})
		ctx := context.Background()

		if err := th.Acquire(ctx, "worker"); err != nil {
			t.Fatalf("acquire failed: %v", err)
		}
		if th.AvailableForType("worker") != 0 {
			t.Errorf("expected 0 worker available, got %d", th.AvailableForType("worker"))
		}

		th.Release("worker")
		if th.AvailableForType("worker") != 1 {
			t.Errorf("expected 1 worker available after release, got %d", th.AvailableForType("worker"))
		}
		if th.Available() != 10 {
			t.Errorf("expected 10 global available after release, got %d", th.Available())
		}
	})

	t.Run("PerTypeBlocksGlobal", func(t *testing.T) {
		th := NewThrottle(2, map[string]int{
			"worker": 5,
		})
		ctx := context.Background()

		if err := th.Acquire(ctx, "worker"); err != nil {
			t.Fatalf("acquire 1 failed: %v", err)
		}
		if err := th.Acquire(ctx, "worker"); err != nil {
			t.Fatalf("acquire 2 failed: %v", err)
		}

		ctx2, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if err := th.Acquire(ctx2, "worker"); err == nil {
			t.Fatal("expected acquire to block on global limit")
		}
	})

	t.Run("UnknownTypeUsesGlobalOnly", func(t *testing.T) {
		th := NewThrottle(2, map[string]int{
			"known": 1,
		})
		ctx := context.Background()

		if err := th.Acquire(ctx, "unknown"); err != nil {
			t.Fatalf("acquire unknown type failed: %v", err)
		}
		if err := th.Acquire(ctx, "unknown"); err != nil {
			t.Fatalf("acquire unknown type 2 failed: %v", err)
		}

		ctx2, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if err := th.Acquire(ctx2, "unknown"); err == nil {
			t.Fatal("expected block on global limit for unknown type")
		}
	})

	t.Run("AvailableForTypeUnknown", func(t *testing.T) {
		th := NewThrottle(5, map[string]int{"known": 2})
		if got := th.AvailableForType("unknown"); got != 5 {
			t.Errorf("expected 5 for unknown type, got %d", got)
		}
	})

	t.Run("ConcurrentStress", func(t *testing.T) {
		const limit = 5
		const goroutines = 20
		const iterations = 50

		th := NewThrottle(limit, nil)
		ctx := context.Background()

		var maxConcurrent atomic.Int32
		var current atomic.Int32
		var wg sync.WaitGroup

		for i := 0; i < goroutines; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < iterations; j++ {
					if err := th.Acquire(ctx, ""); err != nil {
						t.Errorf("acquire failed: %v", err)
						return
					}
					c := current.Add(1)
					for {
						old := maxConcurrent.Load()
						if c <= old || maxConcurrent.CompareAndSwap(old, c) {
							break
						}
					}
					time.Sleep(time.Microsecond)
					current.Add(-1)
					th.Release("")
				}
			}()
		}
		wg.Wait()

		if max := maxConcurrent.Load(); max > limit {
			t.Errorf("max concurrent %d exceeded limit %d", max, limit)
		}
		if th.Available() != limit {
			t.Errorf("expected %d available after all done, got %d", limit, th.Available())
		}
	})
}
