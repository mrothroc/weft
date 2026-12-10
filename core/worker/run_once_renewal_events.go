package worker

import (
	"context"
	"encoding/json"
	"sync"
	"time"
	"wefthq.dev/weft/core/executor"
)

// renewalEventPump observes only accepted grants. One bounded, nonblocking
// handoff stays outside acknowledgment timing; sink I/O can never revoke a grant.
type renewalEventPump struct {
	handle  *LeaseHandle
	budget  time.Duration
	cues    chan *renewalController
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	session *executor.RunEventSession
	bound   context.Context
	ready   chan struct{}
}

func newRenewalEventPump(h *LeaseHandle, cadence time.Duration) *renewalEventPump {
	ctx, cancel := context.WithCancel(h.Context())
	p := &renewalEventPump{handle: h, budget: min(cadence, executor.TerminalDrainBudget), cues: make(chan *renewalController, 1), ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go p.run()
	return p
}
func (p *renewalEventPump) bind(ctx context.Context, s *executor.RunEventSession) {
	p.mu.Lock()
	p.session = s
	p.bound = ctx
	if p.ready == nil {
		p.ready = make(chan struct{})
	}
	select {
	case <-p.ready:
	default:
		close(p.ready)
	}
	p.mu.Unlock()
}
func (p *renewalEventPump) TryObserveAccepted(c *renewalController, before uint64) {
	c.mu.Lock()
	accepted := !c.stopped && c.epoch > before && c.now().Before(c.deadline)
	c.mu.Unlock()
	if !accepted || p.ctx.Err() != nil || !p.handle.Active() {
		return
	}
	select {
	case p.cues <- c:
	default:
	}
}
func snapshotAcceptedRenewalObservation(c *renewalController) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	facts := renewalRecordingObservation{state: "not_applicable"}
	if c.observer != nil {
		facts = c.observer.recordingObservation(c.handle.binding.Lease)
	}
	scope := "latest-accepted"
	if facts.closed {
		scope = "recording-frontier"
	}
	return map[string]any{"recording_frontier_epoch": facts.frontier, "recording_closed": facts.closed, "authority_deadline": c.deadline.UTC(), "renewal_epoch": c.epoch, "record_status_known": facts.known, "record_activity_stale": facts.stale, "accepted_record_epoch": facts.accepted, "persisted_record_epoch": facts.persisted, "last_persisted_server_time": facts.anchor, "record_state": facts.state, "observation_scope": scope}
}
func emitAcceptedRenewalObservation(ctx context.Context, s *executor.RunEventSession, facts map[string]any, h *LeaseHandle) {
	data, err := json.Marshal(facts)
	if err != nil {
		return
	}
	for _, kind := range []string{"renewal_observation", "workspace_renewal_record"} {
		// An already attempted delivery retains its unconfirmed receipt on cancel;
		// orderly shutdown must not start the next informational projection.
		if ctx.Err() != nil || !h.Active() {
			return
		}
		_, _ = s.Deliver(ctx, executor.RunEvent{Kind: kind, Payload: data})
	}
}
func (p *renewalEventPump) run() {
	defer close(p.done)
	p.mu.Lock()
	if p.ready == nil {
		p.ready = make(chan struct{})
	}
	ready := p.ready
	p.mu.Unlock()
	var pending *renewalController
	for {
		select {
		case <-p.ctx.Done():
			return
		case c := <-p.cues:
			pending = c
		case <-ready:
			// Binding wakes the sole consumer without another renewal or sink I/O
			// on the producer. Disable the closed signal after its one notification.
			ready = nil
		}
		p.mu.Lock()
		s, bound := p.session, p.bound
		p.mu.Unlock()
		if p.ctx.Err() != nil {
			return
		}
		if s == nil || pending == nil || !p.handle.Active() {
			continue
		}
		// Coalesce a cue already queued at bind with the retained cue. There is
		// still only one queued slot and one latest observation to deliver.
		select {
		case pending = <-p.cues:
		default:
		}
		facts := snapshotAcceptedRenewalObservation(pending)
		pending = nil
		ctx, cancel := context.WithTimeout(bound, p.budget)
		stop := context.AfterFunc(p.ctx, cancel)
		emitAcceptedRenewalObservation(ctx, s, facts, p.handle)
		stop()
		cancel()
	}
}
func (p *renewalEventPump) Close() {
	p.cancel()
	select {
	case <-p.done:
	case <-time.After(executor.TerminalDrainBudget):
	}
}
