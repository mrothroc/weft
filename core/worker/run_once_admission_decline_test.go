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

type admissionDeclineProbe struct {
	declines atomic.Int32
	binding  executor.LeaseBinding
}

func (*admissionDeclineProbe) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (p *admissionDeclineProbe) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref {
		return errors.New("decline lost captured authority")
	}
	p.binding = binding
	p.declines.Add(1)
	return nil
}
func TestRunOnceProcessGroupAdmissionDeclinesOnce(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		name := "standalone"
		if adopted {
			name = "adopted_pool"
		}
		t.Run(name, func(t *testing.T) {
			authority := &admissionDeclineProbe{}
			reporter := &wfMockBackend{}
			var engines, releases atomic.Int32
			factory := func(string) (executor.RuntimeEngine, error) {
				engines.Add(1)
				return nil, errors.New("engine forbidden")
			}
			lease := executor.TaskLease{TaskID: "admission-task", ExecutionID: "admission-execution", LeaseToken: "admission-grant", LeaseGeneration: "epoch", Run: fixtureRun("admission-grant", "epoch")}
			loop := NewWorkerLoop(authority, reporter, nil, factory, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
			runner := loop.runOnceExecutor()
			runner.config.processGroupsSupported = func() bool { return false }
			input := RunInput{Lease: lease, Authority: authority, NextSequence: 1, Release: func() { releases.Add(1) }}
			if adopted {
				captured, handle, err := loop.captureExecution(t.Context(), &lease, input.Release)
				if err != nil {
					t.Fatal(err)
				}
				defer loop.retireExecution(handle)
				input.Lease = *captured
				input.handle = handle
			}
			_, err := runner.RunOnce(t.Context(), input)
			if err == nil || !strings.Contains(err.Error(), "process-group") {
				t.Fatalf("unsupported process groups admitted: %v", err)
			}
			if got := authority.declines.Load(); got != 1 {
				t.Fatalf("post-capture process-group refusal declined %d times, want exactly one", got)
			}
			if !authority.binding.Run.Equal(lease.Run) || authority.binding.Lease != lease.Run.Lease {
				t.Fatal("decline changed captured grant")
			}
			if engines.Load() != 0 {
				t.Fatal("admission refusal entered engine")
			}
			if adopted {
				if releases.Load() != 0 || !input.handle.Active() {
					t.Fatal("seam retired caller-owned adopted handle")
				}
				loop.retireExecution(input.handle)
			}
			if releases.Load() != 1 || authority.declines.Load() != 1 {
				t.Fatal("retirement changed release or decline ownership")
			}
		})
	}
}
