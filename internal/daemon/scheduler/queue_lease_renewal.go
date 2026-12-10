package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"wefthq.dev/weft/internal/daemon/queuecontract"
)

// QueueLeaseTimer is the stoppable portion of a scheduler clock alarm.
type QueueLeaseTimer interface{ Stop() bool }

// QueueLeaseOptions supplies acquisition-local clock seams. Zero values use time.
// Now and AfterFunc must use the same clock and be safe for concurrent calls.
// Provider clocks (including injected clocks) must share this host time domain;
// the protocol cannot detect excessive additive-provider clock skew.
type QueueLeaseOptions struct {
	Now       func() time.Time
	AfterFunc func(time.Duration, func()) QueueLeaseTimer
}

// QueueLeaseOwner maintains one captured scheduler token. Closing renewal is
// distinct from losing authority: a timeout may still settle after the cutoff.
// Consumers use this captured owner for local admission; the provider ledger
// makes the authoritative lifecycle decision inside its writer transaction.
type QueueLeaseOwner struct {
	sessionID               string
	mu                      sync.Mutex
	queue                   queuecontract.Queue
	lease                   queuecontract.WorkLease
	ctx                     context.Context
	cancel                  context.CancelCauseFunc
	forwardCtx              context.Context
	forwardCancel           context.CancelFunc
	now                     func() time.Time
	after                   func(time.Duration, func()) QueueLeaseTimer
	window, tolerance       time.Duration
	expiry, deadline, bound time.Time
	closed, retired         bool
	loss                    error
	epoch                   uint64
	cadence, watch, cutoff  QueueLeaseTimer
	pending                 context.CancelFunc
	parentStop              func() bool
}

type queueLeaseContextKey struct{}

// NewQueueLeaseOwner validates the grant and bootstraps maintenance before
// executor effects. lifetime bounds renewal only, never the execution context.
func NewQueueLeaseOwner(parent context.Context, q queuecontract.Queue, lease queuecontract.WorkLease, lifetime time.Duration, opts QueueLeaseOptions) (*QueueLeaseOwner, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AfterFunc == nil {
		opts.AfterFunc = func(d time.Duration, f func()) QueueLeaseTimer { return time.AfterFunc(d, f) }
	}
	lease.ExpiresAt = lease.ExpiresAt.Round(0) // wire expiry has no monotonic component
	received := opts.Now()
	window := lease.ExpiresAt.Sub(received)
	if lease.LeaseToken == "" || window/3 <= 0 || lifetime <= 0 || !received.Add(window).Equal(lease.ExpiresAt) {
		return nil, errors.New("scheduler requires a finite unexpired queue acquisition")
	}
	tolerance := min(window/100, 100*time.Millisecond)
	deadline, usable := queueAcknowledgedDeadline(lease.ExpiresAt, received, tolerance)
	if !usable || deadline.Sub(received)/3 <= 0 {
		return nil, errors.New("scheduler requires usable confirmed queue authority")
	}
	ctx, cancel := context.WithCancelCause(queuecontract.WithAcquisition(parent, lease))
	o := &QueueLeaseOwner{queue: q, lease: lease, cancel: cancel, now: opts.Now, after: opts.AfterFunc, window: window, tolerance: tolerance, expiry: lease.ExpiresAt}
	o.ctx = context.WithValue(ctx, queueLeaseContextKey{}, o)
	o.forwardCtx, o.forwardCancel = context.WithCancel(context.WithoutCancel(parent))
	o.deadline = deadline
	o.bound = received.Add(lifetime)
	o.mu.Lock()
	o.armWatchLocked()
	o.cutoff = o.after(o.bound.Sub(o.now()), o.StopMaintenance)
	o.parentStop = context.AfterFunc(parent, o.StopMaintenance)
	o.mu.Unlock()
	if err := o.renew(); err != nil {
		o.Retire()
		return nil, err
	}
	return o, nil
}

// QueueLeaseFromContext returns only this acquisition's owner, never a task map.
func QueueLeaseFromContext(ctx context.Context) *QueueLeaseOwner {
	o, _ := ctx.Value(queueLeaseContextKey{}).(*QueueLeaseOwner)
	return o
}
func (o *QueueLeaseOwner) Context() context.Context { return o.ctx }
func (o *QueueLeaseOwner) AcquisitionID() string {
	if o == nil {
		return ""
	}
	return o.lease.AcquisitionID
}
func (o *QueueLeaseOwner) BindSession(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sessionID != "" && o.sessionID != id {
		return false
	}
	o.sessionID = id
	return true
}
func (o *QueueLeaseOwner) SessionID() string {
	if o == nil {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sessionID
}
func (o *QueueLeaseOwner) Deadline() time.Time     { o.mu.Lock(); defer o.mu.Unlock(); return o.deadline }
func (o *QueueLeaseOwner) MaintenanceClosed() bool { o.mu.Lock(); defer o.mu.Unlock(); return o.closed }

// CanSettle checks local evidence at fallback admission. It cannot cancel or
// undo provider operations already sent over stdio.
func (o *QueueLeaseOwner) CanSettle() bool {
	if o == nil {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.retired && o.loss == nil && o.now().Before(o.deadline)
}

func (o *QueueLeaseOwner) armWatchLocked() {
	if o.watch != nil {
		o.watch.Stop()
	}
	deadline := o.deadline
	o.watch = o.after(deadline.Sub(o.now()), func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if !o.retired && o.deadline.Equal(deadline) && !o.now().Before(deadline) {
			o.loseLocked(errors.New("confirmed acquisition expired"))
		}
	})
}

func (o *QueueLeaseOwner) scheduleLocked() {
	if !o.closed {
		headroom := o.deadline.Sub(o.now())
		delay := min(o.window/3, headroom/3)
		if delay <= 0 {
			o.loseLocked(errors.New("confirmed acquisition has no renewal headroom"))
			return
		}
		o.cadence = o.after(delay, func() { go func() { _ = o.renew() }() })
	}
}

func (o *QueueLeaseOwner) closeLocked() {
	o.closed = true
	o.epoch++
	if o.cadence != nil {
		o.cadence.Stop()
	}
	if o.cutoff != nil {
		o.cutoff.Stop()
	}
	if o.pending != nil {
		o.pending()
		o.pending = nil
	}
}

// StopMaintenance abandons the renewal campaign, not confirmed authority. The
// expiry watchdog intentionally survives this operation, including at cutoff B.
func (o *QueueLeaseOwner) StopMaintenance() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closeLocked()
}

// Retire releases local resources after queue settlement or daemon shutdown.
func (o *QueueLeaseOwner) Retire() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.retired = true
	o.closeLocked()
	if o.watch != nil {
		o.watch.Stop()
	}
	if o.parentStop != nil {
		o.parentStop()
	}
	o.cancel(context.Canceled)
	o.forwardCancel()
}

func (o *QueueLeaseOwner) loseLocked(err error) {
	if o.loss != nil || o.retired {
		return
	}
	o.loss = fmt.Errorf("scheduler queue lease lost: %w", err)
	o.closeLocked()
	o.cancel(o.loss)
	o.forwardCancel()
	if notify, ok := o.queue.(interface {
		NotifyAcquisitionLoss(context.Context, queuecontract.WorkLease) error
	}); ok && o.lease.AcquisitionID != "" {
		capture := o.lease
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(o.ctx), 5*time.Second)
			defer cancel()
			if err := notify.NotifyAcquisitionLoss(ctx, capture); err != nil {
				slog.Warn("scheduler loss notification not acknowledged", "item_key", capture.Item.Key)
			}
		}()
	}
	attrs := []any{"item_key", o.lease.Item.Key, "error", err}
	var refusal *RenewalAckRefusal
	if errors.As(err, &refusal) {
		attrs = append(attrs, "bound", refusal.Bound)
	}
	slog.Warn("scheduler queue renewal lost", attrs...)
}

func (o *QueueLeaseOwner) renew() error {
	o.mu.Lock()
	// Parent cancellation propagates synchronously, but its AfterFunc may not
	// have closed maintenance yet. Shutdown does not revoke settlement authority.
	if o.ctx.Err() != nil || !o.now().Before(o.bound) {
		o.closeLocked()
	}
	if o.closed {
		o.mu.Unlock()
		return nil
	}
	start := o.now()
	previous := o.deadline
	if !start.Before(previous) {
		o.loseLocked(errors.New("renewal started after expiry"))
		err := o.loss
		o.mu.Unlock()
		return err
	}
	// The rolling validity budget is request-start anchored; Extend receives
	// only its additive deficit against the last acknowledged provider expiry.
	target := start.Add(o.window)
	if target.After(o.bound) {
		target = o.bound
	}
	confirmed := o.expiry
	by := target.Sub(confirmed)
	if by <= 0 {
		o.scheduleLocked()
		o.mu.Unlock()
		return nil
	}
	callCtx, cancel := context.WithCancel(o.ctx)
	o.pending = cancel
	epoch := o.epoch
	o.mu.Unlock()
	// One campaign awaits its own call. The independent cutoff/expiry callbacks
	// cancel local waiting even if the provider ignores cancellation.
	type reply struct {
		expiry    time.Time
		completed time.Time
		err       error
	}
	replies := make(chan reply, 1)
	go func() {
		next, err := o.queue.Extend(callCtx, o.lease.LeaseToken, by)
		completed := o.now() // Host completion, before channel delivery or owner lock.
		replies <- reply{expiry: next, completed: completed, err: err}
	}()
	var r reply
	select {
	case r = <-replies:
	case <-callCtx.Done():
		r.err = callCtx.Err()
	}
	cancel()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ctx.Err() != nil || !o.now().Before(o.bound) {
		o.closeLocked()
	}
	if o.closed || o.epoch != epoch {
		return nil
	}
	o.pending = nil
	if r.err != nil {
		o.loseLocked(r.err)
		return o.loss
	}
	accepted := o.now()
	expiry := r.expiry.Round(0)
	deadline, usable := queueAcknowledgedDeadline(expiry, start, o.tolerance)
	var bound RenewalAckBound
	switch {
	case expiry.IsZero() || !start.Add(expiry.Sub(start)).Equal(expiry):
		bound = RenewalAckNonFiniteExpiry
	case !expiry.After(confirmed):
		bound = RenewalAckNotAdvancing
	case expiry.After(target.Add(o.tolerance)):
		bound = RenewalAckPastHorizon
	case expiry.After(o.bound):
		bound = RenewalAckPastAttemptCap
	case !usable:
		bound = RenewalAckNonFiniteExpiry
	}
	if bound != "" {
		o.loseLocked(&RenewalAckRefusal{Bound: bound})
		return o.loss
	}
	// Expiry E is a provider deadline, not an arrival timestamp. Both host
	// completion Tdone and under-lock acceptance R must retain old authority.
	// On the non-decreasing clock these renewals assume, the accepted expiry
	// advances beyond `confirmed` and the margin grows by at most that advance,
	// so `previous` <= `deadline`; past-attempt-cap is refused above, so
	// `deadline` < `expiry` <= `o.bound`. Any `at` at or past `deadline` or
	// `o.bound` is therefore also at or past `previous`, and the earlier
	// renewal-deadline case reports it first. The acknowledged-deadline and
	// attempt-cutoff limits are unreachable and are not listed.
	for _, at := range []time.Time{r.completed, accepted} {
		var limit string
		switch {
		case at.IsZero():
			limit = "host timestamp availability"
		case !at.Before(confirmed):
			limit = "confirmed expiry"
		case !at.Before(previous):
			limit = "renewal deadline"
		}
		if limit != "" {
			o.loseLocked(&RenewalAckRefusal{Bound: RenewalAckLate, Limit: limit})
			return o.loss
		}
	}
	o.expiry = expiry
	o.deadline = deadline
	o.armWatchLocked()
	o.scheduleLocked()
	return nil
}

// queueAcknowledgedDeadline mirrors worker request-start validity minus margin
// (worker-lease-lifecycle.md:155-160). Queue replies lack ServerTime, so shared
// clocks within tolerance are a precondition, not something validation detects.
func queueAcknowledgedDeadline(expiry, start time.Time, tolerance time.Duration) (time.Time, bool) {
	span := expiry.Sub(start)
	if expiry.IsZero() || span <= tolerance || !start.Add(span).Equal(expiry) {
		return time.Time{}, false
	}
	validity := span - tolerance
	margin := min(validity/100, 100*time.Millisecond)
	deadline := start.Add(validity - margin)
	return deadline, deadline.After(start)
}
