package pluginserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/contextio"
)

const (
	maxConcurrentRequests = 8
	shutdownHookTimeout   = transport.DefaultShutdownTimeout * 4 / 5
)

// ErrDrainUnconfirmed means shared resources may still be in use. A process
// owner can exit, but it must avoid ordinary teardown of those resources.
var ErrDrainUnconfirmed = errors.New("plugin request drain unconfirmed")

type outboundFrame struct {
	message any
	result  chan error
}

type sessionWorkKey struct{}

// sessionWork owns work that outlives its initiating request but must join
// before the server releases its dispatcher and store.
type sessionWork struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex // Serializes admission with the start of the final join.
	runs   sync.WaitGroup
}

func (w *sessionWork) start(run func()) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx.Err() != nil {
		return false
	}
	w.runs.Go(run)
	return true
}

func (w *sessionWork) stop() <-chan struct{} {
	w.mu.Lock()
	w.cancel()
	w.mu.Unlock()
	done := make(chan struct{})
	go func() {
		w.runs.Wait()
		close(done)
	}()
	return done
}

type serveSession struct {
	intake        context.Context
	stopIntake    context.CancelCauseFunc
	handlers      context.Context
	stopHandlers  context.CancelFunc
	forceHandlers context.CancelFunc
	stopParent    func() bool
	output        context.Context
	stopOutput    context.CancelFunc
	frames        chan outboundFrame
	writerDone    chan struct{}
	sealed        chan struct{}
	interruptible bool
	writerErr     error // published by closing writerDone
	queue         *requestQueue
	work          *sessionWork

	runtimeContext bool
}

func newServeSession(parent context.Context, w io.Writer) *serveSession {
	intake, stopIntake := context.WithCancelCause(context.WithoutCancel(parent))
	workCtx, stopWork := context.WithCancel(intake)
	work := &sessionWork{ctx: workCtx, cancel: stopWork}
	forced, forceHandlers := context.WithCancel(context.WithoutCancel(parent))
	handlerParent := context.WithValue(forced, shutdownContextKey{}, forced)
	handlerParent = context.WithValue(handlerParent, sessionWorkKey{}, work)
	var handlers context.Context
	var stopHandlers context.CancelFunc
	if deadline, ok := parent.Deadline(); ok {
		handlers, stopHandlers = context.WithDeadline(handlerParent, deadline)
	} else {
		handlers, stopHandlers = context.WithCancel(handlerParent)
	}
	cancelFromParent := func() {
		stopIntake(parent.Err())
		stopHandlers()
	}
	stopParent := context.AfterFunc(parent, cancelFromParent)
	if parent.Err() != nil {
		cancelFromParent()
	}
	output, stopOutput := context.WithCancel(context.WithoutCancel(parent))
	s := &serveSession{
		intake: intake, stopIntake: stopIntake, handlers: handlers, stopHandlers: stopHandlers,
		forceHandlers: forceHandlers, stopParent: stopParent, output: output, stopOutput: stopOutput,
		frames: make(chan outboundFrame), writerDone: make(chan struct{}),
		queue: newRequestQueue(), sealed: make(chan struct{}), work: work,
	}
	if deadline, ok := w.(contextio.DeadlineWriter); ok && deadline.SetWriteDeadline(time.Time{}) == nil {
		s.interruptible = true
		w = deadlineFrameOutput{ctx: s.output, file: deadline}
	} else if _, ok := w.(io.Closer); ok {
		s.interruptible = true
	}
	go s.writeFrames(w)
	go s.queue.serve(s)
	return s
}

func (s *serveSession) send(ctx context.Context, message any) error {
	frame := outboundFrame{message: message, result: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.writerDone:
		return s.outputError()
	case <-s.sealed:
		return io.ErrClosedPipe
	case s.frames <- frame:
	}
	select {
	case err := <-frame.result:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.writerDone:
		return s.outputError()
	}
}

func (s *serveSession) outputError() error {
	if s.writerErr != nil {
		return s.writerErr
	}
	return io.ErrClosedPipe
}

type deadlineFrameOutput struct {
	ctx  context.Context
	file contextio.DeadlineWriter
}

func (w deadlineFrameOutput) Write(p []byte) (int, error) {
	interrupt := func() {}
	if closer, ok := w.file.(io.Closer); ok {
		interrupt = func() { _ = closer.Close() }
	}
	n, _, err := contextio.Write(w.ctx, w.file, p, interrupt)
	return n, err
}

type completeFrameOutput struct{ io.Writer }

func (w completeFrameOutput) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

func (s *serveSession) writeFrames(w io.Writer) {
	defer close(s.writerDone)
	if closer, ok := w.(io.Closer); ok {
		// For a pipe whose Close interrupts Write, use it only on forced exit.
		interrupted := make(chan struct{})
		stop := context.AfterFunc(s.output, func() {
			_ = closer.Close()
			close(interrupted)
		})
		defer func() {
			if !stop() {
				<-interrupted
			}
		}()
	}
	writer := transport.NewWriter(completeFrameOutput{w})
	for {
		select {
		case <-s.sealed:
			return
		case frame := <-s.frames:
			select {
			case <-s.sealed:
				return
			default:
			}
			err := writer.WriteFrame(frame.message)
			frame.result <- err
			if err != nil {
				s.writerErr = err
				s.stopIntake(err)
				return
			}
		}
	}
}

func (s *serveSession) finish(dispatcher transport.Dispatcher, explicit bool, serveErr error) error {
	defer s.stopOutput()
	defer s.stopHandlers()
	defer s.forceHandlers()
	defer s.stopParent()
	workDone := s.work.stop()
	if serveErr != nil {
		s.stopIntake(serveErr)
		s.stopHandlers()
	}
	close(s.queue.incoming)
	budget, stopBudget := context.WithTimeout(context.WithoutCancel(s.intake), shutdownHookTimeout)
	defer stopBudget()
	grace := time.AfterFunc(shutdownHookTimeout*3/4, func() {
		s.stopHandlers()
		s.forceHandlers()
	})
	defer grace.Stop()

	var drainErr error
	requestsDone := s.queue.done
	for requestsDone != nil || workDone != nil {
		select {
		case <-requestsDone:
			requestsDone = nil
		case <-workDone:
			workDone = nil
		case <-budget.Done():
			drainErr = ErrDrainUnconfirmed
			requestsDone, workDone = nil, nil
		}
	}
	if drainErr == nil {
		if hook, ok := dispatcher.(transport.ShutdownDispatcher); explicit && ok && budget.Err() == nil {
			drainErr = runShutdownHook(budget, hook)
		}
	}
	close(s.sealed)
	select {
	case <-s.writerDone:
		return s.result(serveErr, drainErr)
	case <-budget.Done():
		s.stopOutput()
		if !s.interruptible {
			// The caller contract requires an interruption mechanism for an
			// output that can block. A late result still cannot enqueue.
			select {
			case <-s.writerDone:
			default:
				return firstServeError(serveErr, ErrDrainUnconfirmed, nil)
			}
		}
	}
	<-s.writerDone
	return s.result(serveErr, drainErr)
}

func runShutdownHook(ctx context.Context, hook transport.ShutdownDispatcher) error {
	result := make(chan error, 1)
	go func() { result <- hook.HandleShutdown(ctx) }()
	select {
	case err := <-result:
		if err != nil {
			return fmt.Errorf("plugin shutdown hook: %w", err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: plugin shutdown hook: %v", ErrDrainUnconfirmed, ctx.Err())
	}
}

func (s *serveSession) result(serveErr, drainErr error) error {
	if serveErr == nil {
		serveErr = context.Cause(s.intake)
	}
	return firstServeError(serveErr, drainErr, s.writerErr)
}

func firstServeError(serveErr, drainErr, writeErr error) error {
	if drainErr != nil {
		if serveErr != nil {
			return errors.Join(serveErr, drainErr)
		}
		return drainErr
	}
	if serveErr != nil {
		return serveErr
	}
	return writeErr
}

type shutdownContextKey struct{}

// detachedRequest keeps request values and drops the RPC's cancellation. A
// serving session still owns cancellation of the detached work during drain.
func detachedRequest(ctx context.Context) (context.Context, context.CancelFunc) {
	forced, ok := ctx.Value(shutdownContextKey{}).(context.Context)
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if !ok {
		return detached, cancel
	}
	stop := context.AfterFunc(forced, cancel)
	if forced.Err() != nil {
		cancel()
	}
	return detached, func() { stop(); cancel() }
}

func detachedRequestTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	detached, release := detachedRequest(ctx)
	bounded, cancel := context.WithTimeout(detached, timeout)
	return bounded, func() { cancel(); release() }
}
