package worker

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

// Done exposes each select-loop entry, so the test can prove a cue was handled
// before bind rather than racing bind against the first receive.
type renewalCycleContext struct {
	context.Context
	cycles chan struct{}
}

func (c renewalCycleContext) Done() <-chan struct{} { c.cycles <- struct{}{}; return c.Context.Done() }

type pendingRenewalSink struct {
	mu        sync.Mutex
	events    []executor.RunEvent
	delivered chan struct{}
}

func (s *pendingRenewalSink) Deliver(_ context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	s.delivered <- struct{}{}
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}
func TestRenewalEventPumpRetainsCueBeforeBind(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "live"
		if lost {
			name = "lost_before_bind"
		}
		t.Run(name, func(t *testing.T) {
			lease := executor.TaskLease{LeaseToken: "pending-grant", LeaseGeneration: "epoch", Run: fixtureRun("pending-grant", "epoch")}
			_, h, err := captureRunExecution(t.Context(), &lease, nil, nil, false, func(context.Context, executor.LeaseLoss) {})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Retire()
			ctx, cancel := context.WithCancel(h.Context())
			cycles := make(chan struct{}, 16)
			pump := &renewalEventPump{handle: h, budget: time.Second, cues: make(chan *renewalController, 1), ctx: renewalCycleContext{ctx, cycles}, cancel: cancel, done: make(chan struct{})}
			defer pump.Close()
			controller := newRenewalController(h, nil, time.Second)
			controller.observer = newLeaseRenewalObserver()
			controller.deadline = time.Now().Add(time.Minute)
			controller.epoch = 1
			go pump.run()
			wait := func(signal <-chan struct{}, message string) {
				t.Helper()
				select {
				case <-signal:
				case <-time.After(time.Second):
					t.Fatal(message)
				}
			}
			wait(cycles, "pump did not start")
			pump.TryObserveAccepted(controller, 0)
			wait(cycles, "pump did not consume initial pre-bind cue")
			controller.mu.Lock()
			controller.epoch = 2
			controller.mu.Unlock()
			pump.TryObserveAccepted(controller, 1)
			wait(cycles, "pump did not consume latest pre-bind cue")
			sink := &pendingRenewalSink{delivered: make(chan struct{}, 4)}
			session, err := executor.NewRunEventSession(h.binding, sink, 1)
			if err != nil {
				t.Fatal(err)
			}
			if lost {
				h.Lose(executor.LeaseLossCancelled, context.Canceled)
			}
			pump.bind(h.Context(), session)
			if !lost {
				wait(sink.delivered, "pre-bind accepted renewal observation was lost")
				wait(sink.delivered, "pre-bind workspace renewal record was lost")
			}
			pump.Close()
			sink.mu.Lock()
			defer sink.mu.Unlock()
			want := 2
			if lost {
				want = 0
			}
			if len(sink.events) != want {
				t.Fatalf("pending cue events=%d want=%d", len(sink.events), want)
			}
			for i, e := range sink.events {
				kinds := []string{"renewal_observation", "workspace_renewal_record"}
				if e.Kind != kinds[i] {
					t.Fatalf("unexpected pending event kind: %s", e.Kind)
				}
				var facts struct {
					Epoch uint64 `json:"renewal_epoch"`
				}
				if err := json.Unmarshal(e.Payload, &facts); err != nil || facts.Epoch != 2 {
					t.Fatalf("pending cue did not coalesce to latest epoch: %s err=%v", e.Payload, err)
				}
			}
		})
	}
}
