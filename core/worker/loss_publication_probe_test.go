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

// Hold the winning callback between latch publication and callback completion.
// This pins the same counter assertion used by the confirmed-outcome fixture.
func TestWorkerPreconfirmationLossPublicationProbe(t *testing.T) {
	f, _ := workflowFinalizerCase(t, "human")
	loop := f.loop(true, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var published, released atomic.Int32
	loop.SetLeaseLossObserver(func(executor.LeaseLoss, string) { published.Add(1) })
	lease, h, err := loop.captureExecution(ctx, f.lease, func() { close(entered); <-release; released.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	defer loop.retireExecution(h)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	cancel()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("winning callback not reached")
	}
	err = loop.runTask(h.Context(), lease)
	if !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("winning loss was not returned: %v", err)
	}
	if published.Load() != 0 || released.Load() != 0 {
		t.Fatal("probe did not expose pending winning callback")
	}
	unblock()
	h.Retire() // The caller-owned join already guarantees completion.
	if published.Load() == 0 || released.Load() != 1 {
		t.Fatal("retirement lost winning publication or release")
	}

}
