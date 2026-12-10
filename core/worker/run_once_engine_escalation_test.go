//go:build unix

package worker

import (
	"errors"
	"slices"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestRunOnceEngineEscalationOneTerminalBothModes(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "workflow"}[workflow], func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			if !workflow {
				f.lease.Workflow = nil
			}
			f.lease.LeaseTimeout = 5 * time.Minute
			backend := &poolEffectBackend{}
			factory := func(string) (executor.RuntimeEngine, error) {
				return &wfMockEngine{err: &executor.EscalationError{Question: "fixture decision"}}, nil
			}
			gates := approvingGates()
			w := NewWorkflowRunner(backend, factory, f.provider, gates)
			runner := NewRunOnceExecutor(RunOnceConfig{Workflow: w, Reporter: backend, Provisioner: f.provider, EngineFactory: factory, Gates: gates})
			observation, err := runner.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
			var handled *executor.HandledRunError
			trace := backend.trace.snapshot()
			if !errors.As(err, &handled) || observation.Terminal.Kind != executor.TerminalReportEscalate || !observation.Terminal.Confirmed || slices.Contains(trace, "fail") || slices.Contains(trace, "complete") {
				t.Fatalf("outcome=%+v trace=%v err=%v", observation.Terminal, trace, err)
			}
			n := 0
			for _, entry := range trace {
				if entry == "escalate" {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("escalation reports=%d", n)
			}
		})
	}
}

func TestRunOnceTypedNilEscalationFailsWithoutPanic(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("typed-nil workflow escalation panicked: %v", p)
		}
	}()
	f := newTrustWorkspace(t, false)
	f.lease.LeaseTimeout = 5 * time.Minute
	backend := &poolEffectBackend{}
	var empty *executor.EscalationError
	factory := func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{err: empty}, nil }
	gates := approvingGates()
	runner := NewRunOnceExecutor(RunOnceConfig{Workflow: NewWorkflowRunner(backend, factory, f.provider, gates), Reporter: backend, Provisioner: f.provider, EngineFactory: factory, Gates: gates})
	out, err := runner.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
	if err == nil || out.Terminal.Kind != executor.TerminalReportFail || !out.Terminal.Confirmed || backend.escalation != nil {
		t.Fatalf("typed nil did not fail once: %+v %v", out.Terminal, err)
	}
}
