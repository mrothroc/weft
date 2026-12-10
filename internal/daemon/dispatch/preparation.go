package dispatch

import (
	"context"
	"errors"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// DefaultPreparationTimeout bounds the whole Prepare-to-Submit interval. It is
// independent of execution timeouts and does not limit an admitted ad hoc run.
const DefaultPreparationTimeout = 10 * time.Minute

type preparationBudget struct {
	caller     context.Context
	ctx        context.Context
	cancel     context.CancelFunc
	controlled bool
}

type preparationDeadlineCause struct{}

func (preparationDeadlineCause) Error() string { return "preparation deadline exceeded" }
func (preparationDeadlineCause) Unwrap() error { return context.DeadlineExceeded }

var errPreparationDeadline = preparationDeadlineCause{}

type controlledPreparationDeadlineKey struct{}

func deadlinePrecedesCaller(deadline time.Time, caller context.Context) bool {
	callerDeadline, ok := caller.Deadline()
	return !ok || deadline.Before(callerDeadline)
}

func preparationDeadlineExpired(ctx context.Context) bool {
	if ctx.Err() != context.DeadlineExceeded {
		return false
	}
	if context.Cause(ctx) == errPreparationDeadline {
		return true
	}
	controlledExpiry, _ := ctx.Value(controlledPreparationDeadlineKey{}).(func() bool)
	return controlledExpiry != nil && controlledExpiry()
}

type preparedAttempt interface {
	setPreparation(*preparationBudget)
	FinalizeSession(context.Context)
}

func prepareAttempt[T preparedAttempt](s *Service, ctx context.Context, prepare func(context.Context) (T, error)) (T, error) {
	timeout := s.deps.PreparationTimeout
	if timeout <= 0 {
		timeout = DefaultPreparationTimeout
	}
	source := execproc.TimeoutSourceFromContext(ctx, "dispatch-preparation")
	bounded, cancel := controlledTimeout(ctx, timeout, source, s.preparationTimeout)
	b := &preparationBudget{caller: ctx, ctx: bounded, cancel: cancel, controlled: source != nil}
	handedOff := false
	defer func() {
		if !handedOff {
			cancel()
		}
	}()
	var zero T
	if err := bounded.Err(); err != nil {
		cancel()
		return zero, err
	}
	p, err := prepare(bounded)
	if err != nil {
		err = errors.Join(err, bounded.Err())
		cancel()
		return zero, err
	}
	// Admission resolution may replace a handle with its recorded replay. Attach
	// invocation state afterwards, never to the serialized admission snapshot.
	p.setPreparation(b)
	if err := bounded.Err(); err != nil {
		p.FinalizeSession(bounded)
		cancel()
		return zero, err
	}
	handedOff = true
	return p, nil
}

func (p *PreparedEnqueue) setPreparation(b *preparationBudget)    { p.preparation = b }
func (p *PreparedRedispatch) setPreparation(b *preparationBudget) { p.preparation = b }
func (p *PreparedDispatch) setPreparation(b *preparationBudget) {
	p.preparation = b
	if p.pool != nil {
		p.pool.setPreparation(b)
	}
}

func (b *preparationBudget) release() {
	if b != nil {
		b.cancel()
	}
}

func (b *preparationBudget) submissionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if b == nil {
		return context.WithCancel(ctx)
	}
	deadline, ok := b.ctx.Deadline()
	ownsDeadline := ok && deadlinePrecedesCaller(deadline, b.caller) && deadlinePrecedesCaller(deadline, ctx)
	if b.controlled {
		bounded, cancel := intersectControlledContexts(ctx, b.ctx)
		if ownsDeadline {
			// The injected timer uses execproc's shared deadline cause.
			// Attribute it only when the budget has expired and both callers are live.
			bounded = context.WithValue(bounded, controlledPreparationDeadlineKey{}, func() bool {
				return b.ctx.Err() == context.DeadlineExceeded && b.caller.Err() == nil && ctx.Err() == nil
			})
		}
		return bounded, cancel
	}
	var cause error
	if ownsDeadline {
		cause = errPreparationDeadline
	}
	return intersectContextsWithCause(ctx, b.ctx, cause)
}

func (b *preparationBudget) executionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if b == nil {
		return context.WithCancel(ctx)
	}
	// Keep actual caller deadlines and cancellation, without making execution a
	// descendant of the artificial preparation deadline.
	return intersectContexts(ctx, b.caller)
}

// intersectContexts retains ctx's values and observes both callers. A deadline
// on other is installed as a real child deadline, so Err remains DeadlineExceeded
// rather than being converted to Canceled by the cancellation callback.
func intersectContexts(ctx, other context.Context) (context.Context, context.CancelFunc) {
	return intersectContextsWithCause(ctx, other, nil)
}

func intersectContextsWithCause(ctx, other context.Context, cause error) (context.Context, context.CancelFunc) {
	var bounded context.Context
	var cancel context.CancelFunc
	if deadline, ok := other.Deadline(); ok {
		bounded, cancel = context.WithDeadlineCause(ctx, deadline, cause)
	} else {
		bounded, cancel = context.WithCancel(ctx)
	}
	propagate := func() {
		if other.Err() != context.DeadlineExceeded {
			cancel()
		}
	}
	stop := context.AfterFunc(other, propagate)
	if other.Err() != nil {
		propagate()
	}
	return bounded, func() { stop(); cancel() }
}

// advertisedDeadline reports the wall-clock deadline an injected timer stands
// for. execproc's injected-expiry context owns the expiry, its cause and the
// error mapping, but reports only its parent's deadline. Dispatch callees read
// Deadline to fix the recovery cutoff and to intersect budgets, so dispatch adds
// that one method and leaves every other answer to execproc.
type advertisedDeadline struct {
	context.Context
	deadline time.Time
}

func (c advertisedDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

// unarmed is the timer of a budget that cannot win. The budget still travels on
// execproc's injected-expiry context, so a parent that expires by event reads
// as DeadlineExceeded here too, but its own owner is never armed.
func unarmed(time.Duration) <-chan struct{} { return nil }

// controlledTimeout bounds ctx by timeout. Without a source it is the real
// fallback timer. With one, the earlier of the parent's deadline and this
// budget decides: only a budget that can win arms its owner.
func controlledTimeout(ctx context.Context, timeout time.Duration, source execproc.TimeoutSource, fallback func(context.Context, time.Duration) (context.Context, context.CancelFunc)) (context.Context, context.CancelFunc) {
	if source == nil {
		return fallback(ctx, timeout)
	}
	deadline := time.Now().Add(timeout)
	if earlier, ok := ctx.Deadline(); ok && !deadline.Before(earlier) {
		return execproc.TimeoutContext(ctx, timeout, unarmed)
	}
	child, cancel := execproc.TimeoutContext(ctx, timeout, source)
	return advertisedDeadline{Context: child, deadline: deadline}, cancel
}

// controlledDeadline is execproc.DeadlineContext that also advertises deadline.
// The source is armed for the time remaining, not for a caller's duration.
func controlledDeadline(ctx context.Context, deadline time.Time, source execproc.TimeoutSource) (context.Context, context.CancelFunc) {
	child, cancel := execproc.DeadlineContext(ctx, deadline, source)
	return advertisedDeadline{Context: child, deadline: deadline}, cancel
}

// intersectControlledContexts is intersectContexts for a secondary budget whose
// expiry is an injected event. Such a context advertises a deadline no real
// timer enforces, so installing it with context.WithDeadline would expire on the
// wall clock instead of the event. execproc cannot take another context as the
// expiry event, so dispatch presents other's expiry as the timeout source; the
// expiry, its cause and the error mapping remain execproc's. When the primary
// deadline is earlier, ctx supplies the expiry and its cause, as in the real
// route, and other's expiry is ignored.
func intersectControlledContexts(ctx, other context.Context) (context.Context, context.CancelFunc) {
	deadline, bounded := ctx.Deadline()
	secondary, hasSecondary := other.Deadline()
	secondaryWins := hasSecondary && (!bounded || secondary.Before(deadline))
	expired := make(chan struct{})
	child, cancel := execproc.TimeoutContext(ctx, 0, func(time.Duration) <-chan struct{} { return expired })
	var propagated sync.Once
	propagate := func() {
		propagated.Do(func() {
			if other.Err() != context.DeadlineExceeded {
				cancel()
				return
			}
			if secondaryWins {
				// An expiry already present must be visible when this returns,
				// as a past real deadline would be.
				close(expired)
				<-child.Done()
			}
		})
	}
	callbackDone := make(chan struct{})
	stop := context.AfterFunc(other, func() { defer close(callbackDone); propagate() })
	if other.Err() != nil {
		propagate()
	}
	result := child
	if secondaryWins {
		result = advertisedDeadline{Context: child, deadline: secondary}
	}
	var once sync.Once
	return result, func() {
		once.Do(func() {
			cancel()
			if !stop() {
				<-callbackDone
			}
		})
	}
}
