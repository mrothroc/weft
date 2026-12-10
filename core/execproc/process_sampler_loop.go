package execproc

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// ProcessCensusSampler owns one periodic acquisition stream. Hosts return the
// same instance from every native probe; direct Census calls remain fresh.
type ProcessCensusSampler struct {
	source      ProcessCensusSource
	clock       censusClock
	mu          sync.Mutex
	subscribers map[*observedCommand]*censusSubscription
	timer       censusTimer
	last        time.Time
	generation  uint64
	timerEpoch  uint64
	sequence    uint64
	acquiring   bool
	cancel      context.CancelFunc
}
type processCensusProvider interface{ ProcessCensusSampler() *ProcessCensusSampler }
type censusDelivery struct {
	snapshot ProcessCensusSnapshot
	err      error
	sequence uint64
}
type censusSubscription struct {
	sampler   *ProcessCensusSampler
	tracked   *observedCommand
	ctx       context.Context
	cancel    context.CancelFunc
	active    atomic.Bool
	pending   atomic.Int64
	mailbox   chan censusDelivery
	scope     ProcessCensusScope // sampler.mu
	fastUntil time.Time          // sampler.mu
}

func NewProcessCensusSampler(source ProcessCensusSource) *ProcessCensusSampler {
	return &ProcessCensusSampler{source: source, clock: wallCensusClock{}, subscribers: make(map[*observedCommand]*censusSubscription)}
}

func (t *observedCommand) restartFastLocked() {
	now := time.Now()
	if t.now != nil {
		now = t.now()
	}
	until := now.Add(time.Second)
	if until.After(t.fastUntil) {
		t.fastUntil = until
	}
}

func (s *ProcessCensusSampler) observe(ctx context.Context, t *observedCommand) {
	ctx, cancel := context.WithCancel(ctx)
	sub := &censusSubscription{sampler: s, tracked: t, ctx: ctx, cancel: cancel, mailbox: make(chan censusDelivery, 1), scope: t.censusScope()}
	t.mu.Lock()
	sub.fastUntil = t.fastUntil
	t.mu.Unlock()
	sub.active.Store(true)
	s.mu.Lock()
	if len(s.subscribers) == 0 {
		s.generation++
		s.last = s.clock.Now()
	}
	s.subscribers[t] = sub
	s.armLocked()
	s.mu.Unlock()
	defer sub.remove()
	sub.run()
}

// armLocked changes scheduling only; it never calls a probe or observer.
func (s *ProcessCensusSampler) armLocked() {
	s.timerEpoch++
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if len(s.subscribers) == 0 || s.acquiring {
		return
	}
	now := s.clock.Now()
	interval := 100 * time.Millisecond
	for _, sub := range s.subscribers {
		if now.Before(sub.fastUntil) {
			interval = 5 * time.Millisecond
			break
		}
	}
	delay := s.last.Add(interval).Sub(now)
	if delay < 0 {
		// Drop missed ticks instead of spinning zero-delay catch-up callbacks.
		// This also gives independent projection workers a scheduling opportunity.
		delay = interval - now.Sub(s.last)%interval
	}
	generation := s.generation
	epoch := s.timerEpoch
	s.timer = s.clock.AfterFunc(delay, func() { s.tick(generation, epoch) })
}

func (s *ProcessCensusSampler) tick(generation, epoch uint64) {
	s.mu.Lock()
	if generation != s.generation || epoch != s.timerEpoch || len(s.subscribers) == 0 || s.acquiring {
		s.mu.Unlock()
		return
	}
	s.timer = nil
	s.acquiring = true
	s.last = s.clock.Now()
	s.sequence++
	sequence := s.sequence
	subscribers := make([]*censusSubscription, 0, len(s.subscribers))
	scopes := make([]ProcessCensusScope, 0, len(s.subscribers))
	for _, sub := range s.subscribers {
		subscribers = append(subscribers, sub)
		scopes = append(scopes, sub.scope)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()
	snapshot, err := s.source.Snapshot(ctx, scopes)
	cancel()
	s.mu.Lock()
	current := generation == s.generation
	s.mu.Unlock()
	if current {
		delivery := censusDelivery{snapshot: snapshot, err: err, sequence: sequence}
		for _, sub := range subscribers {
			sub.deliver(delivery)
		}
	}
	// Keep acquisition and publication serialized: a worker may update scheduling
	// while fan-out is in progress, but cannot start the next snapshot early.
	s.mu.Lock()
	s.acquiring = false
	s.cancel = nil
	s.armLocked()
	s.mu.Unlock()
	if !current {
		for _, sub := range subscribers {
			if sub.tracked.samplerEvent("stale_result", "acquisition returned after its generation ended", false) {
				// This result can arrive after final evidence. Log outside acquisition,
				// publication and subscriber shutdown so diagnostics stall no observer.
				log.Printf("execproc: census stale_result leader=%d nonce=%s: acquisition returned after its generation ended", sub.tracked.leader.PID, sub.tracked.nonce)
			}
		}
	}
}

func (sub *censusSubscription) deliver(delivery censusDelivery) {
	if !sub.active.Load() || sub.ctx.Err() != nil {
		return
	}
	// tick serializes publication, so this is the only sender. The worker may
	// concurrently take the pending frame; retry if it won that race. A frame
	// removed here was never sampled by this subscriber and contributes nothing.
	sub.pending.Add(1)
	for {
		select {
		case sub.mailbox <- delivery:
			return
		default:
		}
		select {
		case <-sub.mailbox:
			sub.pending.Add(-1)
		default:
		}
	}
}

func (sub *censusSubscription) remove() {
	if !sub.active.Swap(false) {
		return
	}
	sub.cancel()
	s := sub.sampler
	s.mu.Lock()
	delete(s.subscribers, sub.tracked)
	if len(s.subscribers) == 0 {
		s.generation++
		if s.cancel != nil {
			s.cancel()
		}
	}
	s.armLocked()
	s.mu.Unlock()

	sub.tracked.samplerEvent("fenced", "subscription stopped; queued results cannot mutate ownership", false)
}

func (sub *censusSubscription) update() {
	scope := sub.tracked.censusScope()
	sub.tracked.mu.Lock()
	fastUntil := sub.tracked.fastUntil
	sub.tracked.mu.Unlock()
	s := sub.sampler
	s.mu.Lock()
	if sub.active.Load() {
		sub.scope = scope
		sub.fastUntil = fastUntil
		s.armLocked()
	}
	s.mu.Unlock()
}
