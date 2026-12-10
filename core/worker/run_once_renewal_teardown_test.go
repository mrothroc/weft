package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

type teardownRenewalSink struct {
	entered chan struct{}
	mu      sync.Mutex
	kinds   []string
}

func (s *teardownRenewalSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	s.mu.Lock()
	s.kinds = append(s.kinds, e.Kind)
	s.mu.Unlock()
	if e.Kind == "renewal_observation" {
		s.entered <- struct{}{}
		<-ctx.Done()
		return executor.EventReceipt{}, ctx.Err()
	}
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}
func waitRenewalSignal(t *testing.T, c <-chan struct{}, reason string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(time.Second):
		t.Fatal(reason)
	}
}
func TestRunOnceRenewalTeardownObservation(t *testing.T) {
	sink := &teardownRenewalSink{entered: make(chan struct{}, 1)}
	refusal := &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: errors.New("engine factory already returned terminal refusal")}
	runner := NewRunOnceExecutor(RunOnceConfig{Reporter: &wfMockBackend{}, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, Sink: sink, EngineFactory: func(string) (executor.RuntimeEngine, error) {
		// Hold the diagnostic until the body returns: only orderly pump shutdown
		// can cancel it, not a following required event or terminal preemption.
		waitRenewalSignal(t, sink.entered, "renewal delivery never entered")
		return nil, refusal
	}})
	lease := executor.TaskLease{LeaseToken: "teardown-grant", LeaseGeneration: "epoch", Run: fixtureRun("teardown-grant", "epoch"), LeaseTimeout: 5 * time.Second}
	observation, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, Authority: &ackWindowRenewer{}, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	if !errors.Is(err, refusal) {
		t.Fatalf("teardown changed body outcome: %v", err)
	}
	if len(observation.Failures) != 1 {
		t.Fatalf("observation taken before canceled diagnostic settled: failures=%v", observation.Failures)
	}
	var failure *executor.SinkDeliveryError
	if !errors.As(observation.Failures[0], &failure) || failure.Kind != "renewal_observation" || !errors.Is(failure, context.Canceled) {
		t.Fatalf("cancellation not disclosed with event identity: %v", observation.Failures)
	}
	if len(observation.Events) != 1 || observation.Events[0].Accepted || observation.Events[0].Guarantee != "delivery-unconfirmed" || observation.Events[0].EventID != failure.EventID {
		t.Fatalf("canceled diagnostic claimed delivered or missing receipt: %+v", observation.Events)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.kinds) != 1 {
		t.Fatalf("teardown admitted another pending event: %v", sink.kinds)
	}
}
func TestRenewalEventPumpClosePrompt(t *testing.T) {
	for _, phase := range []string{"idle_exited", "unbound_pending", "blocked_delivery"} {
		t.Run(phase, func(t *testing.T) {
			lease := executor.TaskLease{LeaseToken: "close-grant", LeaseGeneration: "epoch", Run: fixtureRun("close-grant", "epoch")}
			_, h, err := captureRunExecution(t.Context(), &lease, nil, nil, false, func(context.Context, executor.LeaseLoss) {})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Retire()
			pump := newRenewalEventPump(h, executor.TerminalDrainBudget)
			defer pump.Close()
			controller := newRenewalController(h, nil, time.Second)
			controller.observer = newLeaseRenewalObserver()
			controller.deadline = time.Now().Add(time.Minute)
			controller.epoch = 1
			switch phase {
			case "blocked_delivery":
				sink := &teardownRenewalSink{entered: make(chan struct{}, 1)}
				session, err := executor.NewRunEventSession(h.binding, sink, 1)
				if err != nil {
					t.Fatal(err)
				}
				pump.bind(h.Context(), session)
				pump.TryObserveAccepted(controller, 0)
				waitRenewalSignal(t, sink.entered, "blocking renewal did not enter")
			case "unbound_pending":
				pump.TryObserveAccepted(controller, 0)
			default:
				pump.Close()
				waitRenewalSignal(t, pump.done, "idle consumer did not exit")
			}
			closed := make(chan struct{})
			go func() { pump.Close(); close(closed) }()
			waitRenewalSignal(t, closed, "Close waited for TerminalDrainBudget instead of consumer exit")
			select {
			case <-pump.done:
			default:
				t.Fatal("Close returned without joining the consumer")
			}
		})
	}
}

type ackWindowRenewer struct {
	mu     sync.Mutex
	rpc    context.Context
	calls  atomic.Int32
	inside atomic.Bool
}

func (r *ackWindowRenewer) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (r *ackWindowRenewer) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	r.mu.Lock()
	r.rpc = ctx
	r.mu.Unlock()
	r.inside.Store(true)
	defer r.inside.Store(false)
	r.calls.Add(1)
	now := time.Now().UTC()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Second)}, nil
}
