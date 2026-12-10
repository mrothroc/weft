package plugin

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type observedAdmissionContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *observedAdmissionContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestCancellationMutexWait(t *testing.T) {
	var mu transportMutex
	mu.Lock()
	var once sync.Once
	release := func() { once.Do(mu.Unlock) }
	defer release()
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &observedAdmissionContext{Context: parent, waiting: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- mu.LockContext(ctx) }()
	select {
	case <-ctx.waiting:
	case <-time.After(cancellationWatchdog):
		t.Error("admission did not enter a cancellable wait")
	}
	cancel()
	if err := awaitCancellation(t, result, release); !errors.Is(err, context.Canceled) {
		if err == nil {
			mu.Unlock()
		}
		t.Errorf("waiting lock cancellation = %v", err)
	}
	release()
	checkCtx, stop := context.WithTimeout(context.Background(), cancellationWatchdog)
	defer stop()
	if err := mu.LockContext(checkCtx); err != nil {
		t.Fatal("cancelled waiter retained ownership", err)
	}
	mu.Unlock()
}

func TestTransportMutexCleanupCoalesces(t *testing.T) {
	var mu transportMutex
	mu.Lock()
	key := new(int)
	called := 0
	for i := 0; i < 100; i++ {
		mu.runOrDefer(key, func() { called++ })
	}
	if called != 0 || len(mu.pending) != 1 {
		t.Fatal("held mutex did not coalesce cleanup without running it")
	}
	mu.Unlock()
	if called != 1 || len(mu.pending) != 0 {
		t.Fatal("owner did not drain cleanup on unlock")
	}
}

func TestTransportMutexCleanupRacesUnlock(t *testing.T) {
	for i := 0; i < 100; i++ {
		var mu transportMutex
		var called atomic.Int32
		mu.Lock()
		done := make(chan struct{})
		go func() {
			mu.runOrDefer(new(int), func() { called.Add(1) })
			close(done)
		}()
		mu.Unlock()
		select {
		case <-done:
		case <-time.After(cancellationWatchdog):
			t.Fatal("cleanup registration blocked on ownership")
		}
		if called.Load() != 1 {
			t.Fatal("cleanup stranded across owner release")
		}
	}
}

type cancelOnOwnedContext struct {
	context.Context
	mu      *transportMutex
	cancel  context.CancelFunc
	cleanup func()
}

func (c *cancelOnOwnedContext) Err() error {
	if len(c.mu.gate) != 0 {
		c.mu.runOrDefer(c, c.cleanup)
		c.cancel()
	}
	return c.Context.Err()
}

func TestTransportMutexCancelledOwnerDrainsCleanup(t *testing.T) {
	var mu transportMutex
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := 0
	ctx := &cancelOnOwnedContext{Context: parent, mu: &mu, cancel: cancel, cleanup: func() { called++ }}
	if err := mu.LockContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("fixture did not cancel after acquiring ownership", err)
	}
	if called != 1 {
		t.Fatal("cancelled admission skipped mandatory cleanup before releasing ownership")
	}
}
