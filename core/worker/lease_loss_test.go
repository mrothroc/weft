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

func lossTestBinding() executor.LeaseBinding {
	run := fixtureRun("secret-token", "opaque-a")
	run.RunID = "guard-fixture-run"
	return executor.LeaseBinding{Run: run, ExecutionID: "execution-a", TaskID: "task-a", Lease: executor.LeaseRef{Token: "secret-token", Generation: "opaque-a"}}
}

func TestLeaseHandleLossIsOneWay(t *testing.T) {
	var releases, observations, winners atomic.Int32
	handle := newLeaseHandle(context.Background(), lossTestBinding(), func() { releases.Add(1) }, func(loss executor.LeaseLoss) {
		observations.Add(1)
		if loss.ExecutionID != "execution-a" || loss.Reason != executor.LeaseLossOwnerMismatch || loss.ObservedAt.IsZero() {
			t.Errorf("incorrect loss event: execution=%s reason=%s", loss.ExecutionID, loss.Reason)
		}
	})
	cause := errors.New("foreign owner")
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if handle.Lose(executor.LeaseLossOwnerMismatch, cause) {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	handle.Retire()
	handle.Retire()
	if winners.Load() != 1 || observations.Load() != 1 {
		t.Fatalf("loss did not have one winner: winners=%d observations=%d", winners.Load(), observations.Load())
	}
	if releases.Load() != 1 {
		t.Fatalf("permit released %d times; want exactly once", releases.Load())
	}
	if !errors.Is(context.Cause(handle.Context()), executor.ErrLeaseLost) {
		t.Fatal("loss did not cancel execution with lease-loss cause")
	}
	if err := handle.Check(); !errors.Is(err, executor.ErrLeaseLost) || !errors.Is(err, cause) {
		t.Fatalf("lost admission did not retain cause: %v", err)
	}
	if handle.Active() || handle.Lose(executor.LeaseLossExpired, nil) {
		t.Fatal("retired loss resurrected")
	}
}

func TestLeaseHandlePermitReleasedBeforeObserverAndDrain(t *testing.T) {
	permit := make(chan struct{}, 1)
	permit <- struct{}{}
	observerEntered, unblockObserver, loseDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handle := newLeaseHandle(context.Background(), lossTestBinding(), func() { <-permit }, func(executor.LeaseLoss) {
		close(observerEntered)
		<-unblockObserver
	})
	defer func() { close(unblockObserver); <-loseDone }()
	go func() { handle.Lose(executor.LeaseLossExpired, nil); close(loseDone) }()
	select {
	case <-observerEntered:
	case <-time.After(time.Second):
		t.Fatal("loss observer not invoked")
	}
	select {
	case permit <- struct{}{}:
		<-permit
	case <-time.After(time.Second):
		t.Fatal("polling permit was not available before observer/drain")
	}
	if handle.Context().Err() == nil {
		t.Fatal("observer delayed execution cancellation")
	}
	select {
	case <-loseDone:
		t.Fatal("blocking observer fixture did not block")
	default:
	}
}

func TestLeaseHandleSettlingAndParentCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	var releases atomic.Int32
	handle := newLeaseHandle(parent, lossTestBinding(), func() { releases.Add(1) }, nil)
	if err := handle.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	if handle.Active() {
		t.Fatal("settling still admits renewals")
	}
	if err := handle.Check(); !errors.Is(err, errLeaseSettling) {
		t.Fatalf("settling admitted an effect: %v", err)
	}
	// An ownership refusal during terminal delivery still loses this handle.
	if !handle.Lose(executor.LeaseLossOwnerMismatch, nil) {
		t.Fatal("settling report refusal did not lose lease")
	}
	if err := handle.ConfirmTerminal(); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("lost terminal report treated as confirmed: %v", err)
	}
	cancel()
	handle.Retire()
	if releases.Load() != 1 {
		t.Fatalf("permit released %d times; want exactly once", releases.Load())
	}

	parent, cancel = context.WithCancel(context.Background())
	handle = newLeaseHandle(parent, lossTestBinding(), nil, nil)
	cancel()
	if err := handle.Check(); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("parent cancellation left admission open: %v", err)
	}
	var lost *executor.LeaseLostError
	if !errors.As(handle.Check(), &lost) || lost.Loss.Reason != executor.LeaseLossCancelled {
		t.Fatal("caller cancellation did not produce cancelled vocabulary")
	}
	handle.Retire()
}

func TestLeaseHandleHealthyRetirementHasNoLoss(t *testing.T) {
	var releases, observations atomic.Int32
	binding := lossTestBinding()
	handle := newLeaseHandle(context.Background(), binding, func() { releases.Add(1) }, func(executor.LeaseLoss) { observations.Add(1) })
	binding.TaskID = "changed"
	if handle.Binding().TaskID != "task-a" {
		t.Fatal("binding is mutable")
	}
	captured, ok := executor.LeaseBindingFromContext(context.WithoutCancel(handle.Context()))
	if !ok || !captured.Equal(lossTestBinding()) {
		t.Fatal("detached reporting lost the immutable binding")
	}
	if err := handle.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	if err := handle.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	if !handle.CanCleanup() {
		t.Fatal("confirmed terminal report did not permit checkpoint cleanup")
	}
	handle.Retire()
	if observations.Load() != 0 || releases.Load() != 1 {
		t.Fatalf("healthy retirement: observations=%d releases=%d", observations.Load(), releases.Load())
	}
	if handle.Lose(executor.LeaseLossExpired, nil) {
		t.Fatal("late callback revoked healthy retired execution")
	}
}

func TestBeginSettlingAdmitsOneTerminalSubmission(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
			defer h.Retire()
			base := &guardTestSource{t: t}
			source := guardTaskSource(base, h)
			if err := h.BeginSettling(); err != nil {
				t.Fatal(err)
			}
			if h.Active() || h.Check() == nil {
				t.Fatal("reserved terminal admitted ordinary effects")
			}
			var err error
			switch kind {
			case "complete":
				err = source.Complete(h.Context(), h.Binding().Lease.Token, executor.RunResult{})
			case "fail":
				err = source.Fail(h.Context(), h.Binding().Lease.Token, "reason")
			case "escalate":
				err = source.Escalate(h.Context(), h.Binding().Lease.Token, executor.EscalationEvent{})
			}
			if err != nil || base.calls.Load() != 1 {
				t.Fatalf("reserved terminal submission denied: %v calls=%d", err, base.calls.Load())
			}
			if err := source.Complete(h.Context(), h.Binding().Lease.Token, executor.RunResult{}); err == nil {
				t.Fatal("duplicate terminal submission admitted")
			}
		})
	}
}
func TestTargetedHeartbeatRevokesSettlingHandle(t *testing.T) {
	loop := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	_, h, captureErr := loop.captureExecution(context.Background(), &executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", ExecutionID: "execution", LeaseToken: "token"}, nil)
	if captureErr != nil {
		t.Fatal(captureErr)
	}
	defer loop.retireExecution(h)
	if err := h.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	loop.consumeHeartbeat(HeartbeatResponse{OK: true, LostLeases: []executor.LeaseLoss{{TaskID: "task", ExecutionID: "execution", Lease: executor.LeaseRef{Token: "token"}, Reason: executor.LeaseLossOwnerMismatch}}}, nil)
	if !errors.Is(context.Cause(h.Context()), executor.ErrLeaseLost) {
		t.Fatal("targeted revocation ignored settling handle")
	}
}

func TestLeaseHandleConfirmedTerminalIgnoresLateLoss(t *testing.T) {
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportComplete, executor.TerminalReportFail, executor.TerminalReportEscalate} {
		t.Run(string(kind), func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			var published, released atomic.Int32
			h := newLeaseHandle(parent, lossTestBinding(), func() { released.Add(1) }, func(executor.LeaseLoss) { published.Add(1) })
			defer h.Retire()
			if err := h.beginTerminal(kind); err != nil {
				t.Fatal(err)
			}
			if err := h.ConfirmTerminal(); err != nil {
				t.Fatal(err)
			}
			for _, reason := range []executor.LeaseLossReason{executor.LeaseLossOwnerMismatch, executor.LeaseLossExpired, executor.LeaseLossNotFound, executor.LeaseLossRenewalRefused, executor.LeaseLossRenewalUnavailable, executor.LeaseLossHeartbeatRefused} {
				if h.Lose(reason, nil) {
					t.Fatalf("confirmed terminal accepted late ownership loss: %s", reason)
				}
			}
			cancel()
			// Synchronize the cancellation callback without timing assumptions.
			var callbacks sync.WaitGroup
			callbacks.Add(1)
			context.AfterFunc(parent, func() { h.Lose(executor.LeaseLossCancelled, context.Canceled); callbacks.Done() })
			callbacks.Wait()
			if err := h.LossError(); err != nil {
				t.Fatalf("confirmed terminal fabricated lease loss: %v", err)
			}
			if !h.CanCleanup() {
				t.Fatal("confirmed terminal blocked recovery cleanup")
			}
			if h.Active() || !errors.Is(h.Check(), errLeaseSettling) {
				t.Fatal("confirmed terminal reopened ordinary admission")
			}
			if h.Lose(executor.LeaseLossOwnerMismatch, nil) {
				t.Fatal("confirmed terminal accepted late ownership loss")
			}
			if err := h.ConfirmTerminal(); err != nil {
				t.Fatal(err)
			}
			h.Retire()
			if published.Load() != 0 {
				t.Fatalf("confirmed terminal published false revocation: %d", published.Load())
			}
			if released.Load() != 1 {
				t.Fatalf("confirmed terminal released permit %d times", released.Load())
			}
		})
	}
}

func TestLeaseHandleSoleTerminalPreservesCancellationImmunity(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	var published atomic.Int32
	h := newLeaseHandle(parent, lossTestBinding(), nil, func(executor.LeaseLoss) { published.Add(1) })
	defer h.Retire()
	if err := h.beginTerminal(executor.TerminalReportFail); err != nil {
		t.Fatal(err)
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	if err := h.beginTerminal(executor.TerminalReportEscalate); err == nil {
		t.Fatal("report continuation admitted")
	}
	if !h.CanCleanup() {
		t.Fatal("confirmed sole Fail withheld cleanup")
	}
	cancel()
	if err := h.LossError(); err != nil {
		t.Fatalf("accepted terminal sequence fabricated cancellation loss: %v", err)
	}
	if h.Lose(executor.LeaseLossCancelled, context.Canceled) || published.Load() != 0 {
		t.Fatal("accepted terminal sequence published false revocation")
	}
	// Ownership candidates after the sole acknowledgment are diagnostics.
	if h.Lose(executor.LeaseLossOwnerMismatch, nil) {
		t.Fatal("confirmed sole Fail accepted ownership refusal")
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatalf("sole confirmation lost to late refusal: %v", err)
	}
	if !h.CanCleanup() || published.Load() != 0 {
		t.Fatal("late ownership refusal changed confirmed cleanup or published")
	}
}
