package dispatch

import (
	"context"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type schedulerCleanupKey struct{}

// SchedulerCleanupScope bounds all cleanup owned by one producer invocation,
// including cleanup already detached when the producer begins shutting down.
type SchedulerCleanupScope struct {
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	deadline  time.Time
	timer     *time.Timer
	timerDone chan struct{}
	// drain is an injected owner for the shutdown drain ceiling. Without one,
	// the ceiling is a real timer; with one, its expiry is the injected event.
	drain     execproc.TimeoutSource
	drainStop chan struct{}
	closeOnce sync.Once
	closed    bool
}

func NewSchedulerInvocationContext(ctx context.Context) (context.Context, *SchedulerCleanupScope) {
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	scope := &SchedulerCleanupScope{ctx: lifetime, cancel: cancel, drain: execproc.TimeoutSourceFromContext(ctx, "dispatch-shutdown-drain")}
	return context.WithValue(ctx, schedulerCleanupKey{}, scope), scope
}
func (s *SchedulerCleanupScope) BeginShutdown(limit time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.deadline.IsZero() {
		return
	}
	if limit <= 0 || limit > dispatchCleanupGrace {
		limit = dispatchCleanupGrace
	}
	s.deadline = time.Now().Add(limit)
	s.timerDone = make(chan struct{})
	if s.drain == nil {
		s.timer = time.AfterFunc(limit, func() { defer close(s.timerDone); s.cancel() })
		return
	}
	fired, stop, done := s.drain(limit), make(chan struct{}), s.timerDone
	s.drainStop = stop
	go func() {
		defer close(done)
		select {
		case <-fired:
			s.cancel()
		case <-stop:
		}
	}()
}
func (s *SchedulerCleanupScope) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		var joined <-chan struct{}
		if s.timer != nil && !s.timer.Stop() {
			joined = s.timerDone
		}
		if s.drainStop != nil {
			// Stop a pending injected ceiling and join its waiter, including a
			// cancel already running, as a stopped real timer would be.
			close(s.drainStop)
			joined = s.timerDone
		}
		s.mu.Unlock()
		s.cancel()
		if joined != nil {
			<-joined
		}
	})
}

func schedulerCleanupContext(ctx context.Context, deadline time.Time, factory func(context.Context, time.Time) (context.Context, context.CancelFunc)) (context.Context, context.CancelFunc) {
	scope, ok := ctx.Value(schedulerCleanupKey{}).(*SchedulerCleanupScope)
	var ceiling time.Time
	if ok {
		scope.mu.Lock()
		if !scope.deadline.IsZero() && scope.deadline.Before(deadline) {
			if scope.drain == nil {
				deadline = scope.deadline
			} else {
				// An injected drain ceiling is enforced only by the scope's
				// cancellation below; a real deadline here would expire it on
				// the wall clock instead of the injected event.
				ceiling = scope.deadline
			}
		}
		scope.mu.Unlock()
	}
	parent := context.WithoutCancel(ctx)
	var child context.Context
	var cancel context.CancelFunc
	if source := execproc.TimeoutSourceFromContext(ctx, "dispatch-detached-cleanup"); source != nil && time.Until(deadline) > 0 {
		child, cancel = controlledDeadline(parent, deadline, source)
	} else {
		child, cancel = factory(parent, deadline)
	}
	if !ok {
		return child, cancel
	}
	if !ceiling.IsZero() {
		child = advertisedDeadline{Context: child, deadline: ceiling}
	}
	done := make(chan struct{})
	stop := context.AfterFunc(scope.ctx, func() { cancel(); close(done) })
	var once sync.Once
	return child, func() {
		once.Do(func() {
			if !stop() {
				<-done
			}
			cancel()
		})
	}
}
