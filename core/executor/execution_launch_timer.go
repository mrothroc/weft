package executor

import (
	"context"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// ExecutionLaunchAttemptContext is ExecutionAttemptContext for the runners'
// engine attempts. Its execution_timeout timer starts when the engine is
// launched (executeAttempt, inside ExecuteObserved), not when this context is
// built, and stops once the engine has returned and its drains have been waited
// for. The runner's own work around the engine, the external-effect baseline
// before it and the post-attempt observation after it, is therefore not charged
// to the engine's budget. ExternalEffectCheckOptions bounds that work instead.
// A context whose engine is never launched never starts its timer.
//
// Expiry takes the same context-error and teardown path as ExecutionAttemptContext:
// Err reports context.DeadlineExceeded, IsExecutionTimeout classifies it, and a
// TimeoutSource carried by the context replaces the real timer when it is armed.
// Deadline reports the armed deadline, or the parent's before launch. The release
// function is never nil.
func ExecutionLaunchAttemptContext(parent context.Context, timeout time.Duration) (context.Context, func()) {
	parent = context.WithValue(parent, executionAttemptKey{}, timeout)
	if timeout <= 0 {
		return parent, func() {}
	}
	child, cancel := context.WithCancelCause(parent)
	timer := &launchTimer{timeout: timeout, cancel: cancel, done: child.Done(), stop: make(chan struct{})}
	return &launchAttemptContext{Context: child, timer: timer}, func() {
		timer.disarm()
		cancel(context.Canceled)
	}
}

type launchTimerKey struct{}

type launchTimer struct {
	timeout time.Duration
	cancel  context.CancelCauseFunc
	done    <-chan struct{}
	stop    chan struct{}

	mu       sync.Mutex
	armed    bool
	disarmed bool
	deadline time.Time
}

// arm starts the timer once. source is the context's TimeoutSource, if any.
func (t *launchTimer) arm(source execproc.TimeoutSource) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.armed || t.disarmed {
		return
	}
	t.armed = true
	t.deadline = time.Now().Add(t.timeout)
	var fired <-chan struct{}
	var timer *time.Timer
	var real <-chan time.Time
	if source != nil {
		fired = source(t.timeout)
	} else {
		timer = time.NewTimer(t.timeout)
		real = timer.C
	}
	go func() {
		if timer != nil {
			defer timer.Stop()
		}
		select {
		case <-fired:
			t.expire()
		case <-real:
			t.expire()
		case <-t.stop:
		case <-t.done:
		}
	}()
}

func (t *launchTimer) expire() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.disarmed {
		t.cancel(context.DeadlineExceeded)
	}
}

// disarm stops the timer for good. An expiry that has not been delivered by the
// time disarm returns never is.
func (t *launchTimer) disarm() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.disarmed {
		t.disarmed = true
		close(t.stop)
	}
}

type launchAttemptContext struct {
	context.Context
	timer *launchTimer
}

func (c *launchAttemptContext) Deadline() (time.Time, bool) {
	parent, ok := c.Context.Deadline()
	c.timer.mu.Lock()
	armed, deadline := c.timer.armed, c.timer.deadline
	c.timer.mu.Unlock()
	if !armed || ok && parent.Before(deadline) {
		return parent, ok
	}
	return deadline, true
}

func (c *launchAttemptContext) Err() error {
	if err := c.Context.Err(); err != nil {
		if context.Cause(c.Context) == context.DeadlineExceeded {
			return context.DeadlineExceeded
		}
		return err
	}
	return nil
}

func (c *launchAttemptContext) Value(key any) any {
	if key == (launchTimerKey{}) {
		return c.timer
	}
	return c.Context.Value(key)
}

// armExecutionAttempt starts a launch attempt's timer at the engine launch. It
// is a no-op for any other context, including ExecutionAttemptContext's, whose
// timer is already running.
func armExecutionAttempt(ctx context.Context) {
	if timer, ok := ctx.Value(launchTimerKey{}).(*launchTimer); ok {
		source := execproc.TimeoutSourceFromContext(ctx, "launch-attempt")
		if source == nil {
			source = execproc.TimeoutSourceFromContext(ctx)
		}
		timer.arm(source)
	}
}

// disarmExecutionAttempt stops a launch attempt's timer once the engine has
// returned, so work after the engine is not charged to its budget. A deadline
// that already fired keeps the context's DeadlineExceeded.
func disarmExecutionAttempt(ctx context.Context) {
	if timer, ok := ctx.Value(launchTimerKey{}).(*launchTimer); ok {
		timer.disarm()
	}
}
