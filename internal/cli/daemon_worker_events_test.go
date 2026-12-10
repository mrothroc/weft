package cli

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type workerObserverSink func(context.Context, executor.RunEvent) (executor.EventReceipt, error)

func (f workerObserverSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	return f(ctx, e)
}

func workerObserverEvent() executor.RunEvent {
	return dispatchDisplayFixtureEvent()
}

func workerObserverAccepted(_ context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}

func awaitWorkerObserver(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("worker observer barrier timed out")
	}
}

func TestWorkerEventObserverDeliveryAfterClose(t *testing.T) {
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var writes, closes atomic.Int32
	o := newWorkerEventObserver(func(p []byte) (int, error) { writes.Add(1); return len(p), nil }, func() error { closes.Add(1); return nil }, 1)
	fault := errors.New("physical sink refusal")
	e := workerObserverEvent()
	want := executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Guarantee: "original-refusal"}
	sink := o.wrap(workerObserverSink(func(context.Context, executor.RunEvent) (executor.EventReceipt, error) {
		close(entered)
		<-release
		return want, fault
	}))
	go func() {
		defer close(returned)
		got, err := sink.Deliver(t.Context(), e)
		if got.Guarantee != want.Guarantee || got.Sequence != want.Sequence || !errors.Is(err, fault) {
			t.Errorf("late delivery changed physical receipt/error: %+v %v", got, err)
		}
	}()
	awaitWorkerObserver(t, entered)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	awaitWorkerObserver(t, returned)
	if err := o.Close(); err != nil || writes.Load() != 0 || closes.Load() != 1 {
		t.Fatalf("late writer access or duplicate close: writes=%d closes=%d err=%v", writes.Load(), closes.Load(), err)
	}
}

func TestWorkerEventObserverClosesWriterAfterConsumer(t *testing.T) {
	entered, release, closed, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	o := newWorkerEventObserver(func(p []byte) (int, error) { close(entered); <-release; return len(p), nil }, func() error { close(closed); return nil }, 1)
	_, _ = o.wrap(workerObserverSink(workerObserverAccepted)).Deliver(t.Context(), workerObserverEvent())
	awaitWorkerObserver(t, entered)
	o.seal()
	go func() { _ = o.Close(); close(finished) }()
	select {
	case <-closed:
		close(release)
		awaitWorkerObserver(t, finished)
		t.Fatal("owned writer closed while consumer was in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	awaitWorkerObserver(t, finished)
	awaitWorkerObserver(t, closed)
}

func TestWorkerEventObserverFailuresDoNotCancel(t *testing.T) {
	for _, mode := range []string{"saturation", "broken-writer"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			o := newWorkerEventObserver(func(p []byte) (int, error) {
				if calls.Add(1) == 1 {
					close(entered)
				}
				<-release
				if mode == "broken-writer" {
					return 0, errors.New("broken pipe")
				}
				return len(p), nil
			}, func() error { return nil }, 1)
			var delegated atomic.Int32
			sink := o.wrap(workerObserverSink(func(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
				delegated.Add(1)
				return workerObserverAccepted(ctx, e)
			}))
			for i := 0; i < 4; i++ {
				r, err := sink.Deliver(ctx, workerObserverEvent())
				if err != nil || !r.Accepted || ctx.Err() != nil {
					t.Fatalf("presentation affected execution: %+v %v %v", r, err, ctx.Err())
				}
				if i == 0 {
					awaitWorkerObserver(t, entered)
				}
			}
			close(release)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			if ctx.Err() != nil || delegated.Load() != 4 || o.dropped.Load() == 0 {
				t.Fatalf("failure was not best-effort: ctx=%v delegated=%d dropped=%d", ctx.Err(), delegated.Load(), o.dropped.Load())
			}
		})
	}
}
