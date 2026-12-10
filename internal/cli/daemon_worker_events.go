package cli

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

// workerEventObserver presents acknowledged events without owning execution
// cancellation. Foreground presentation makes a nonblocking attempt; headless
// capture uses an owned framed writer with blocking backpressure.
type workerEventObserver struct {
	mu          sync.Mutex
	sealed      bool
	events      chan dispatchDisplayEvent
	done        chan struct{}
	write       func([]byte) (int, error)
	closeWriter func() error
	closeOnce   sync.Once
	closeErr    error
	dropped     atomic.Int64
	capture     bool
	policy      redaction.PatternPolicy
}

type workerEventSink struct {
	executor.EventSink
	observer *workerEventObserver
}

func installWorkerEventObserver(loop *worker.WorkerLoop, out io.Writer) *workerEventObserver {
	write, closeWriter := workerEventWriter(out)
	o := newWorkerEventObserver(write, closeWriter, 256, logsink.CaptureActive())
	loop.SetRunEventObserver(o.wrap)
	return o
}

func newWorkerEventObserver(write func([]byte) (int, error), closeWriter func() error, capacity int, safe ...bool) *workerEventObserver {
	o := &workerEventObserver{events: make(chan dispatchDisplayEvent, capacity), done: make(chan struct{}), write: write, closeWriter: closeWriter}
	if len(safe) > 0 {
		o.capture = safe[0]
	}
	go o.consume()
	return o
}

func (o *workerEventObserver) wrap(base executor.EventSink) executor.EventSink {
	return &workerEventSink{EventSink: base, observer: o}
}

func (s *workerEventSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	// Never hold presentation admission while a physical operation is in flight.
	r, err := s.EventSink.Deliver(ctx, e)
	switch e.Kind {
	case "state_ack", "gate_evaluation", "workspace_disposition", "recovery_hold":
		frozen, freezeErr := executor.FreezeRunEvent(e)
		if freezeErr != nil {
			s.observer.dropped.Add(1)
			return r, err
		}
		item := dispatchDisplayEvent{event: frozen, confirmed: err == nil && executor.ValidateEventReceipt(e, r) == nil}
		s.observer.mu.Lock()
		if s.observer.sealed {
			s.observer.dropped.Add(1)
		} else {
			select {
			case s.observer.events <- item:
			default:
				s.observer.dropped.Add(1)
			}
		}
		s.observer.mu.Unlock()
	}
	return r, err
}

func (o *workerEventObserver) consume() {
	defer close(o.done)
	disabled := o.write == nil
	for item := range o.events {
		if disabled {
			o.dropped.Add(1)
			continue
		}
		var text string
		var err error
		if o.capture {
			text, err = renderWorkerDisplayEvent(item, redaction.Issued.Matcher(), &o.policy)
		} else {
			text, err = dispatchEventText(item)
		}
		if err == nil && text != "" {
			var n int
			n, err = o.write([]byte(text))
			if err == nil && n != len(text) {
				err = io.ErrShortWrite
			}
		}
		if err != nil {
			o.dropped.Add(1)
			// EAGAIN, partial output and a broken pipe never affect a lease.
			// Disable presentation rather than retry or duplicate a partial line.
			disabled = true
		}
	}
}

func (o *workerEventObserver) seal() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.sealed {
		o.sealed = true
		close(o.events)
	}
}

func (o *workerEventObserver) Close() error {
	o.closeOnce.Do(func() {
		o.seal()
		<-o.done
		if o.closeWriter != nil {
			o.closeErr = o.closeWriter()
		}
	})
	return o.closeErr
}
