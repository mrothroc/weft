package pluginserver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type hardeningPulseCoalescer struct {
	now   func() time.Time
	mu    sync.Mutex
	slots map[hardeningPulseKey]hardeningPulseSlot
}

type hardeningPulseKey struct{ root, worker string }

type hardeningPulseSlot struct {
	next     time.Time
	inFlight bool
}

// hardeningPulseWindow admits at most one liveness pulse per worker per
// second. It sizes the fixture's offered write load against the SQLite writer,
// so it is independent of the fixture lease: a longer lease must not thin the
// pulses the capstone was measured with.
const hardeningPulseWindow = time.Second

func newHardeningPulseCoalescer(now func() time.Time) *hardeningPulseCoalescer {
	return &hardeningPulseCoalescer{now: now, slots: make(map[hardeningPulseKey]hardeningPulseSlot)}
}

// record reserves the worker's slot while the real write runs. The next window
// starts when it returns, including on error, so a slow write cannot queue a
// second one behind it.
func (c *hardeningPulseCoalescer) record(ctx context.Context, root, worker string, write func(context.Context, string, string) error) error {
	key := hardeningPulseKey{root, worker}
	c.mu.Lock()
	slot := c.slots[key]
	if slot.inFlight || c.now().Before(slot.next) {
		c.mu.Unlock()
		return nil
	}
	c.slots[key] = hardeningPulseSlot{inFlight: true}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.slots[key] = hardeningPulseSlot{next: c.now().Add(hardeningPulseWindow)}
		c.mu.Unlock()
	}()
	return write(ctx, root, worker)
}

func TestHardeningPulseCoalescer(t *testing.T) {
	start := time.Now()
	now := start
	pulses := newHardeningPulseCoalescer(func() time.Time { return now })
	type key struct{ root, worker string }
	writes := make(map[key]int)
	write := func(_ context.Context, root, worker string) error {
		writes[key{root, worker}]++
		return nil
	}
	for _, step := range []struct {
		ms int
		key
		want int
	}{
		{0, key{"root", "first"}, 1},
		{250, key{"root", "first"}, 1},
		{250, key{"root", "second"}, 1},
		{250, key{"other-root", "first"}, 1},
		{500, key{"root", "first"}, 1},
		{750, key{"root", "first"}, 1},
		{999, key{"root", "first"}, 1},
		{1000, key{"root", "first"}, 2},
		{1000, key{"root", "second"}, 1},
		{1250, key{"root", "second"}, 2},
		{1999, key{"root", "first"}, 2},
		{2000, key{"root", "first"}, 3},
	} {
		now = start.Add(time.Duration(step.ms) * time.Millisecond)
		if err := pulses.record(t.Context(), step.root, step.worker, write); err != nil {
			t.Fatal(err)
		}
		if got := writes[step.key]; got != step.want {
			t.Errorf("at %dms, %s/%s writes = %d, want %d", step.ms, step.root, step.worker, got, step.want)
		}
	}
}

func TestHardeningPulseCoalescerInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pulses := newHardeningPulseCoalescer(time.Now)
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		cause := errors.New("native pulse failed")
		go func() {
			done <- pulses.record(t.Context(), "root", "first", func(context.Context, string, string) error {
				close(started)
				<-release
				return cause
			})
		}()
		<-started
		time.Sleep(2 * time.Second) // Virtual time while the first write is parked.
		unexpected := func(context.Context, string, string) error {
			t.Error("write admitted while the slot was closed")
			return nil
		}
		if err := pulses.record(t.Context(), "root", "first", unexpected); err != nil {
			t.Error(err)
		}
		peerWritten := false
		if err := pulses.record(t.Context(), "root", "second", func(context.Context, string, string) error {
			peerWritten = true
			return nil
		}); err != nil || !peerWritten {
			t.Errorf("independent worker did not write: %v", err)
		}
		close(release)
		if err := <-done; !errors.Is(err, cause) {
			t.Errorf("first write returned %v, want %v", err, cause)
		}
		if err := pulses.record(t.Context(), "root", "first", unexpected); err != nil {
			t.Error(err)
		}
	})
}
