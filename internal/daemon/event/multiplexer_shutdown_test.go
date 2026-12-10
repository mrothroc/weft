package event

import (
	"testing"
	"time"
	"wefthq.dev/weft/internal/executor"
)

func TestDaemonDrainTimeout_LateSourceCannotSendOnClosedMux(t *testing.T) {
	m := NewMultiplexer(0)
	source := make(chan executor.Event, 2)
	m.Add("attempt", source)
	source <- executor.ProgressEvent{TaskID: "attempt"}
	closed := make(chan struct{})
	go func() { m.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("shutdown waited forever for an unconsumed event")
	}
	source <- executor.CompleteEvent{TaskID: "attempt"}
	close(source)
	if m.ActiveCount() != 0 {
		t.Fatal("forwarder survived output closure")
	}
	m.Close()
}

// Close joins every forwarder before it returns, so the active count observed
// immediately after a parallel Close must already be zero. The old LIFO defer
// order ran wg.Done before active.Add(-1), leaving a window where Close could
// return with a forwarder still counted. This is a probabilistic window
// detector: one run samples that window once, so the iteration count is sized
// high enough that a regression is caught with near certainty (~1s runtime).
func TestMultiplexerCloseLeavesActiveCountZero(t *testing.T) {
	for i := 0; i < 50000; i++ {
		m := NewMultiplexer(0)
		for j := 0; j < 32; j++ {
			m.Add("source", make(chan executor.Event))
		}
		m.Close()
		if got := m.ActiveCount(); got != 0 {
			t.Fatalf("iteration %d: ActiveCount()=%d after Close returned, want 0", i, got)
		}
	}
}
