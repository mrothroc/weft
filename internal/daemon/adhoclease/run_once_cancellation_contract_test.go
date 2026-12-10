//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// ADR 0020 decision 4 distinguishes one typed caller-visible interruption from
// provider reporting: cancellation before preparation authorizes no fallback.
func TestAdhocCancellationExactlyOneTerminalOutcome(t *testing.T) {
	var terminalEvents atomic.Int32
	r := newSemanticRun(t, nil, func(s executor.EventSink) executor.EventSink {
		return &cancellationTerminalWitness{EventSink: s, calls: &terminalEvents}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := r.start(ctx)
	_ = lifecycleReady(t, r)
	cancel()
	got := lifecycleJoined(t, r, result)
	// context.Canceled is the seam's typed cancelled caller outcome; the returned
	// observation correlates that outcome with this invocation, not another report.
	if !errors.Is(got.err, context.Canceled) || got.o.RunID != r.g.Run.RunID || got.o.Attempt != r.g.Run.Attempt {
		t.Fatalf("missing typed cancelled invocation outcome: err=%v observation=%+v", got.err, got.o)
	}
	assertNoSecondInvocationOutcome(t, result)
	assertSingleTerminalEvent(t, got, terminalEvents.Load(), 0)
	if count := terminalRows(t, r); count != 0 || got.o.Terminal.Attempted || got.o.Terminal.Confirmed {
		t.Fatalf("preparation-free cancellation fabricated a provider fallback: reports=%d receipt=%+v", count, got.o.Terminal)
	}
}

type cancellationTerminalWitness struct {
	executor.EventSink
	calls  *atomic.Int32
	cancel context.CancelFunc
}

func (s *cancellationTerminalWitness) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	if event.Kind == "terminal_outcome" {
		s.calls.Add(1)
		// The real finalizer has already frozen its outcome and admitted terminal
		// delivery before emitting this event. Cancel only the caller, not its drain.
		if s.cancel != nil {
			s.cancel()
		}
	}
	return s.EventSink.Deliver(ctx, event)
}

// ADR 0020 decision 4 preserves the sole prepared terminal delivery when caller
// cancellation arrives after preparation; it must not select a second outcome.
func TestAdhocCancellationAfterTerminalPreparation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var terminalEvents atomic.Int32
	r := newSemanticRun(t, nil, func(s executor.EventSink) executor.EventSink {
		return &cancellationTerminalWitness{EventSink: s, calls: &terminalEvents, cancel: cancel}
	})
	result := r.start(ctx)
	_ = lifecycleReady(t, r)
	close(r.e.release)
	got := lifecycleJoined(t, r, result)
	if ctx.Err() != context.Canceled {
		t.Fatal("post-preparation cancellation never occurred")
	}
	if got.err != nil || !got.o.Terminal.Confirmed || got.o.Terminal.Kind != executor.TerminalReportComplete || terminalRows(t, r) != 1 {
		t.Fatalf("prepared outcome not delivered exactly once: err=%v reports=%d receipt=%+v", got.err, terminalRows(t, r), got.o.Terminal)
	}
	assertNoSecondInvocationOutcome(t, result)
	assertSingleTerminalEvent(t, got, terminalEvents.Load(), 1)
}

func assertNoSecondInvocationOutcome(t *testing.T, result <-chan lifecycleObservation) {
	t.Helper()
	select {
	case _, open := <-result:
		if open {
			t.Fatal("duplicate caller-visible terminal outcome")
		}
	case <-t.Context().Done():
		t.Fatal("invocation outcome stream did not close after its sole outcome")
	}
}

func assertSingleTerminalEvent(t *testing.T, got lifecycleObservation, calls int32, want int) {
	t.Helper()
	events := 0
	for _, receipt := range got.o.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			events++
		}
	}
	if events != want || int(calls) != want {
		t.Fatalf("duplicate or missing terminal observation: returned=%d delivered=%d want=%d", events, calls, want)
	}
}

// Cancellation semantics use a barrier engine; real process ownership/drain is
// checked independently by TestAdhocCancellationOwnedProcessIntegration.
func TestAdhocCancellationStopsOwnedEngine(t *testing.T) {
	r := newSemanticRun(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := r.start(ctx)
	ws := lifecycleReady(t, r)
	cancel()
	got := lifecycleJoined(t, r, result)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("missing interruption: %v", got.err)
	}
	if terminalRows(t, r) != 0 || got.o.Terminal.Attempted {
		t.Fatal("interruption fabricated provider report")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal("interruption did not retain recovery workspace")
	}
}
