package fixturephase

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestOffset(t *testing.T) {
	const cadence = 250 * time.Millisecond
	want := [...]time.Duration{0, 31250, 62500, 93750, 125000, 156250, 187500, 218750}
	seen := make(map[time.Duration]bool)
	for _, index := range [...]int{5, 0, 7, 2, 3, 1, 6, 4} {
		got := Offset(cadence, index, len(want))
		if seen[got] || got != want[index]*time.Microsecond || got != Offset(cadence, index, len(want)) {
			t.Errorf("worker %d offset = %s, want %s, duplicate = %t", index, got, want[index]*time.Microsecond, seen[got])
		}
		seen[got] = true
	}
	last := Offset(cadence, len(want)-1, len(want))
	if gap := cadence - last; gap != 31250*time.Microsecond {
		t.Errorf("wrap gap = %s, want 31.25ms", gap)
	}
}

func TestWaitAtSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const workers = 8
		const spacing = 31250 * time.Microsecond
		epoch := time.Now()
		type receipt struct {
			worker int
			at     time.Duration
		}
		ready := make(chan receipt, 2*workers)
		for i := range workers {
			go func() {
				start := epoch.Add(Offset(Cadence, i, workers))
				target := Next(start, Cadence, epoch.Add(-time.Nanosecond))
				for range 2 {
					if err := Wait(t.Context(), target); err != nil {
						t.Error(err)
						return
					}
					ready <- receipt{i, time.Since(epoch)}
					target = Next(start, Cadence, time.Now())
				}
			}()
		}
		for cycle := range 2 {
			for worker := range workers {
				want := receipt{worker, time.Duration(cycle)*Cadence + time.Duration(worker)*spacing}
				if got := <-ready; got != want {
					t.Errorf("eligibility = %+v, want %+v", got, want)
				}
			}
		}
	})
}

func TestWaitCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- Wait(ctx, start.Add(Cadence)) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || time.Since(start) != 0 {
			t.Errorf("wait returned %v at %s", err, time.Since(start))
		}
	})
}
