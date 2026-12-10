//go:build unix

package worker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type refusedLoopGrant struct {
	cancel context.CancelFunc
	calls  atomic.Int32
}

func (p *refusedLoopGrant) LeaseTask(context.Context) (*executor.TaskLease, error) {
	if p.calls.Add(1) > 1 {
		return nil, executor.ErrNoTasks
	}
	return &executor.TaskLease{Run: fixtureRun("grant", "epoch"), ExecutionID: "execution", TaskID: "admission-task", LeaseToken: "grant", LeaseGeneration: "epoch", LeaseTimeout: time.Minute}, nil
}
func (*refusedLoopGrant) RenewLease(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	now := time.Now().UTC()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}
func (p *refusedLoopGrant) DeclineLease(context.Context, executor.LeaseRef) error {
	if p.cancel != nil {
		p.cancel()
	}
	return nil
}
func TestRunLoopAdmissionErrorIsLogged(t *testing.T) {
	logs := terminalLogs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	leaser := &refusedLoopGrant{cancel: cancel}
	loop := NewWorkerLoop(leaser, &wfMockBackend{}, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.runs.cadence = time.Second
	loop.SetRunCapabilityFactory(func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
		return RunExecutionCapabilities{}, errors.New("fixture deterministic admission refusal")
	})
	if err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	text := logs.text()
	for _, want := range []string{"level=ERROR", "task_id=admission-task", "run_id=", "attempt=1", "fixture deterministic admission refusal"} {
		if !strings.Contains(text, want) {
			t.Errorf("run goroutine lost error/identity %q: %s", want, text)
		}
	}
}

func TestRunAdmissionBackoffHoldsCapacityUntilCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	leaser := &refusedLoopGrant{}
	loop := NewWorkerLoop(leaser, &wfMockBackend{}, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.runs.cadence = time.Second
	loop.SetRunCapabilityFactory(func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
		return RunExecutionCapabilities{}, errors.New("deterministic refusal")
	})
	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loop.sem <- struct{}{}
	lease, handle, err := loop.captureExecution(ctx, lease, func() { <-loop.sem })
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan time.Duration, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop.runCapturedTask(ctx, handle, lease, func(err error) {
			if err != nil {
				t.Error(err)
			}
		}, func(ctx context.Context, d time.Duration) bool { waiting <- d; <-ctx.Done(); return false })
	}()
	select {
	case d := <-waiting:
		if d < loop.pollInterval/2 || d >= loop.pollInterval*3/2 {
			t.Errorf("retry delay outside poll jitter bound: %s", d)
		}
	case <-done:
		t.Fatal("admission refusal retired without poll backoff")
	case <-time.After(10 * time.Second):
		t.Fatal("admission wait not reached")
	}
	if len(loop.sem) != 1 {
		t.Error("admission refusal released its capacity before backoff")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("backoff did not honor shutdown")
	}
	if len(loop.sem) != 0 {
		t.Fatal("canceled backoff retained capacity")
	}
}
func TestUntypedRunErrorIsLogged(t *testing.T) {
	logs := terminalLogs(t)
	loop := NewWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	lease := &executor.TaskLease{TaskID: "plain-task", Run: executor.RunBinding{RunID: "plain-run", Attempt: 3}}
	loop.observeRunError(t.Context(), lease, errors.New("untyped run cause"), func(context.Context, time.Duration) bool {
		t.Error("untyped error acquired admission backoff")
		return true
	})
	for _, s := range []string{"level=ERROR", "task_id=plain-task", "run_id=plain-run", "attempt=3", "untyped run cause"} {
		if !strings.Contains(logs.text(), s) {
			t.Errorf("untyped error omitted %s", s)
		}
	}
}
