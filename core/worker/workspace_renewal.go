package worker

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
)

// leaseRenewalObserver keeps accepted activity separate from durable activity.
// One serial consumer owns each acquisition's physical recorder. Its metadata
// lock is never held over a callback, file operation or diagnostic delivery.
type leaseRenewalObserver struct {
	newCloseTimer func(time.Duration) (<-chan time.Time, func())
	mu            sync.Mutex
	replies       map[executor.LeaseRef]LeaseRenewal
	stale         map[executor.LeaseRef]bool
	epochs        map[executor.LeaseRef]uint64
	subscriptions map[executor.LeaseRef]*renewalSubscription
}
type renewalRecord struct {
	reply LeaseRenewal
	epoch uint64
}

// workspaceActivityReplay is guarded by the observer's metadata lock. Its
// completion joins one frontier without closing the recording subscription.
type workspaceActivityReplay struct {
	record   renewalRecord
	ctx      context.Context
	done     chan struct{}
	finished bool
	err      error
}

func (r *workspaceActivityReplay) finish(err error) {
	r.err = err
	r.finished = true
	close(r.done)
}

type renewalSubscription struct {
	sink             func(context.Context, LeaseRenewal) error
	ctx              context.Context
	cancel           context.CancelFunc
	budget           time.Duration
	cue              chan struct{}
	done             chan struct{}
	pending          *renewalRecord
	working          bool
	closing          bool
	persisted        uint64
	anchor           time.Time
	attempted        bool
	err              error
	lastAttempt      uint64
	frontier         *renewalRecord
	frontierContext  context.Context
	frontierAttempts int
	deciding         bool
	repair           bool
	forceReplay      bool
	live             *workspaceActivityReplay
}

func newLeaseRenewalObserver() *leaseRenewalObserver {
	return &leaseRenewalObserver{
		newCloseTimer: newWorkspaceCloseTimer,
		replies:       make(map[executor.LeaseRef]LeaseRenewal),
		stale:         make(map[executor.LeaseRef]bool),
		epochs:        make(map[executor.LeaseRef]uint64),
		subscriptions: make(map[executor.LeaseRef]*renewalSubscription),
	}
}

func newWorkspaceCloseTimer(budget time.Duration) (<-chan time.Time, func()) {
	timer := time.NewTimer(budget)
	return timer.C, func() { timer.Stop() }
}
func (o *leaseRenewalObserver) latest(ref executor.LeaseRef) (LeaseRenewal, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.replies[ref]
	return r, ok
}
func (o *leaseRenewalObserver) record(reply LeaseRenewal) error {
	o.mu.Lock()
	if previous, known := o.replies[reply.Lease]; known && reply.ServerTime.Before(previous.ServerTime) {
		o.mu.Unlock()
		return nil
	}
	epoch := o.epochs[reply.Lease] + 1
	o.mu.Unlock()
	o.recordAccepted(reply, epoch)
	return nil
}
func (o *leaseRenewalObserver) recordAccepted(reply LeaseRenewal, epoch uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if epoch <= o.epochs[reply.Lease] {
		return
	}
	o.replies[reply.Lease] = reply
	o.epochs[reply.Lease] = epoch
	if s := o.subscriptions[reply.Lease]; s != nil && !s.closing {
		s.pending = &renewalRecord{reply, epoch}
		select {
		case s.cue <- struct{}{}:
		default:
		}
	}
}
func (o *leaseRenewalObserver) subscribe(ref executor.LeaseRef, sink func(LeaseRenewal) error) (func(), error) {
	if sink == nil {
		return nil, errors.New("renewal subscription requires a sink")
	}
	return o.subscribeContext(context.Background(), executor.TerminalDrainBudget, ref, func(_ context.Context, r LeaseRenewal) error { return sink(r) })
}
func (o *leaseRenewalObserver) subscribeContext(parent context.Context, budget time.Duration, ref executor.LeaseRef, sink func(context.Context, LeaseRenewal) error) (func(), error) {
	if sink == nil || budget <= 0 {
		return nil, errors.New("renewal subscription requires a sink and finite budget")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.subscriptions[ref]; ok {
		return nil, errors.New("renewal activity already subscribed")
	}
	ctx, cancel := context.WithCancel(parent)
	s := &renewalSubscription{sink: sink, ctx: ctx, cancel: cancel, budget: budget, cue: make(chan struct{}, 1), done: make(chan struct{})}
	if r, ok := o.replies[ref]; ok {
		s.pending = &renewalRecord{r, o.epochs[ref]}
		s.cue <- struct{}{}
	}
	o.subscriptions[ref] = s
	go o.runSubscription(ref, s)
	return func() { _ = o.closeSubscription(context.Background(), ref) }, nil
}
func (o *leaseRenewalObserver) closeSubscription(ctx context.Context, ref executor.LeaseRef) error {
	o.mu.Lock()
	s := o.subscriptions[ref]
	if s == nil {
		o.mu.Unlock()
		return nil
	}
	s.closing = true
	select {
	case s.cue <- struct{}{}:
	default:
	}
	o.mu.Unlock()
	expiry, stop := o.newCloseTimer(executor.TerminalDrainBudget)
	defer stop()
	select {
	case <-s.done:
		o.mu.Lock()
		err := s.err
		o.mu.Unlock()
		return err
	case <-ctx.Done():
		s.cancel()
		return context.Cause(ctx)
	case <-expiry:
		s.cancel()
		return errors.New("workspace renewal observation drain unconfirmed")
	}
}
func (o *leaseRenewalObserver) status(ref executor.LeaseRef) (bool, bool, uint64, uint64, time.Time, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.statusLocked(ref)
}
func (o *leaseRenewalObserver) statusLocked(ref executor.LeaseRef) (bool, bool, uint64, uint64, time.Time, string) {
	s := o.subscriptions[ref]
	if s == nil {
		return false, false, o.epochs[ref], 0, time.Time{}, "not_applicable"
	}
	state := "recorded"
	if s.err != nil {
		state = "failed"
	} else if s.pending != nil || s.working || (s.frontier == nil && s.persisted < o.epochs[ref]) || (s.frontier != nil && s.repair && s.persisted < s.frontier.epoch) {
		state = "pending"
	} else if s.frontier != nil && s.persisted < s.frontier.epoch {
		state = "closed"
	}
	return s.attempted, state != "recorded", o.epochs[ref], s.persisted, s.anchor, state
}
func logWorkspaceRenewalWriteFailure(ref executor.LeaseRef, err error) {
	root := ""
	var rooted interface{ WorkspaceRoot() string }
	if errors.As(err, &rooted) && rooted != nil && nonNilErrorTarget(rooted) {
		root = rooted.WorkspaceRoot()
	}
	slog.Warn("workspace renewal record stale; retrying next renewal", "root", root, "lease_id", LeaseID(ref), "generation", ref.Generation, "error", err)
}

func (o *leaseRenewalObserver) recordingFrontier(ref executor.LeaseRef) (uint64, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.subscriptions[ref]
	if s == nil || s.frontier == nil {
		return 0, false
	}
	return s.frontier.epoch, s.closing
}

// recordingObservation freezes status and its scope in the same metadata read.
// Otherwise cutoff could occur between reading persistence and its frontier.
func (o *leaseRenewalObserver) recordingObservation(ref executor.LeaseRef) renewalRecordingObservation {
	o.mu.Lock()
	defer o.mu.Unlock()
	var result renewalRecordingObservation
	result.known, result.stale, result.accepted, result.persisted, result.anchor, result.state = o.statusLocked(ref)
	if s := o.subscriptions[ref]; s != nil && s.frontier != nil {
		result.frontier, result.closed = s.frontier.epoch, s.closing
	}
	return result
}

type renewalRecordingObservation struct {
	known, stale        bool
	accepted, persisted uint64
	anchor              time.Time
	state               string
	frontier            uint64
	closed              bool
}

func nonNilErrorTarget(target any) bool {
	if target == nil {
		return false
	}
	value := reflect.ValueOf(target)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return !value.IsNil()
	default:
		return true
	}
}
