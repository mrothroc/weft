//go:build unix

package worker

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestRunOnceOutputPreemptsForTerminal(t *testing.T) {
	previous := executor.OutputFlushInterval
	executor.OutputFlushInterval = time.Second
	defer func() { executor.OutputFlushInterval = previous }()
	w, original := deliveryLoop(t, false, false)
	b := &deliveryOutputBackend{deliveryBackend: original, outputEntered: make(chan context.Context, 1)}
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer b.unblock()
	b.lease.LeaseTimeout = time.Minute
	r := NewRunOnceExecutor(RunOnceConfig{Reporter: b, Provisioner: w.provisioner, Gates: w.gateRunner, EngineFactory: func(string) (executor.RuntimeEngine, error) { return &deliveryOutputEngine{release}, nil }})
	done := make(chan error, 1)
	go func() {
		_, err := r.RunOnce(ctx, RunInput{Lease: *b.lease, Authority: w.leaser, ResultExpectation: "observational", NextSequence: 1, RenewalCadence: time.Second})
		done <- err
	}()
	var output context.Context
	select {
	case output = <-b.outputEntered:
	case err := <-done:
		t.Fatalf("direct seam refused before output: %v", err)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("direct seam output not entered")
	}
	close(release)
	select {
	case <-b.entered:
		if output.Err() == nil {
			t.Error("required delivery did not cancel diagnostic")
		}
	case <-time.After(200 * time.Millisecond):
		t.Error("blocking best-effort output delayed required terminal readiness")
	}
	b.unblock()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("direct seam did not stop")
	}
}
