package dispatch

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestSchedulerProducer_SharedCleanupCeiling(t *testing.T) {
	for _, startedBeforeStop := range []bool{false, true} {
		name := "after_stop"
		if startedBeforeStop {
			name = "already_detached"
		}
		t.Run(name, func(t *testing.T) {
			caller, cancelCaller := context.WithCancel(context.WithValue(t.Context(), schedulerRecoveryDeadlineKey{}, time.Now().Add(time.Minute)))
			ctx, scope := NewSchedulerInvocationContext(caller)
			defer scope.Close()
			var cleanup context.Context
			var stop context.CancelFunc
			if startedBeforeStop {
				cleanup, stop = DetachedCleanupContext(ctx)
				defer stop()
			}
			scope.BeginShutdown(20 * time.Millisecond)
			cancelCaller()
			if !startedBeforeStop {
				cleanup, stop = DetachedCleanupContext(ctx)
				defer stop()
			}
			if cleanup.Err() != nil {
				t.Fatal("cleanup inherited immediate caller cancellation")
			}
			select {
			case <-cleanup.Done():
			case <-time.After(time.Second):
				t.Fatal("detached cleanup outlived shared stop ceiling")
			}
			scope.mu.Lock()
			deadline := scope.deadline
			scope.mu.Unlock()
			scope.BeginShutdown(time.Hour)
			scope.mu.Lock()
			defer scope.mu.Unlock()
			if !scope.deadline.Equal(deadline) {
				t.Fatal("stop reset the shared ceiling")
			}
		})
	}
}

func TestSchedulerProducer_CleanupCancelIdempotent(t *testing.T) {
	ctx, scope := NewSchedulerInvocationContext(t.Context())
	defer scope.Close()
	_, stop := DetachedCleanupContext(ctx)
	done := make(chan struct{})
	go func() { stop(); stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("cleanup cancellation is not idempotent")
	}
}

func TestSchedulerProducer_CleanupTimerJoined(t *testing.T) {
	_, scope := NewSchedulerInvocationContext(t.Context())
	entered, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	original := scope.cancel
	var calls atomic.Int32
	var once sync.Once
	scope.cancel = func() {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		original()
	}
	t.Cleanup(func() { once.Do(func() { close(release) }); scope.Close() })
	scope.BeginShutdown(time.Millisecond)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("cleanup timer never entered")
	}
	started := make(chan struct{})
	go func() { close(started); scope.Close(); close(closed) }()
	<-started
	select {
	case <-closed:
		t.Error("scope close returned while its cleanup timer callback remained live")
	case <-time.After(100 * time.Millisecond):
	}
	once.Do(func() { close(release) })
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("scope close did not join released callback")
	}
}

func TestSchedulerProducer_CleanupCloseIdempotent(t *testing.T) {
	_, scope := NewSchedulerInvocationContext(t.Context())
	scope.BeginShutdown(time.Hour)
	scope.Close()
	done := make(chan struct{})
	go func() { scope.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("repeated close waited for a callback that was stopped before starting")
	}
}

// An injected drain owner is the only expiry of the shutdown ceiling: detached
// cleanup outlives the ceiling's wall-clock duration, still advertises it as its
// deadline, ends when the owner fires, and Close joins the waiter.
func TestSchedulerProducer_InjectedDrainCeiling(t *testing.T) {
	for _, firedBeforeClose := range []bool{true, false} {
		name := map[bool]string{true: "fired", false: "closed_pending"}[firedBeforeClose]
		t.Run(name, func(t *testing.T) {
			fired := make(chan struct{})
			var arms atomic.Int32
			var armed time.Duration
			caller := execproc.WithTimeoutSource(t.Context(), nil, func(arm execproc.TimeoutArm) <-chan struct{} {
				if arm.Owner == "dispatch-detached-cleanup" {
					// The cleanup's own grace keeps its real timer.
					real := make(chan struct{})
					timer := time.AfterFunc(arm.Duration, func() { close(real) })
					t.Cleanup(func() { timer.Stop() })
					return real
				}
				if arm.Owner != "dispatch-shutdown-drain" {
					t.Errorf("unexpected timer arm %+v", arm)
					return nil
				}
				arms.Add(1)
				armed = arm.Duration
				return fired
			})
			ctx, scope := NewSchedulerInvocationContext(caller)
			scope.BeginShutdown(20 * time.Millisecond)
			if arms.Load() != 1 || armed != 20*time.Millisecond {
				t.Fatalf("drain ceiling arms = %d with %s; want one 20ms arm", arms.Load(), armed)
			}
			time.Sleep(60 * time.Millisecond)
			cleanup, stop := DetachedCleanupContext(ctx)
			defer stop()
			if deadline, ok := cleanup.Deadline(); !ok || time.Until(deadline) > 0 {
				t.Fatalf("cleanup deadline = %v, %v; want the elapsed shutdown ceiling advertised", deadline, ok)
			}
			select {
			case <-cleanup.Done():
				t.Fatalf("cleanup ended on the wall clock before the drain owner fired: %v", cleanup.Err())
			case <-time.After(100 * time.Millisecond):
			}
			if !firedBeforeClose {
				closed := make(chan struct{})
				go func() { scope.Close(); close(closed) }()
				select {
				case <-closed:
				case <-time.After(time.Second):
					t.Fatal("close did not stop a pending injected ceiling")
				}
				select {
				case <-cleanup.Done():
				case <-time.After(time.Second):
					t.Fatal("close left detached cleanup running")
				}
				return
			}
			defer scope.Close()
			close(fired)
			select {
			case <-cleanup.Done():
			case <-time.After(time.Second):
				t.Fatal("drain owner fired but detached cleanup kept running")
			}
		})
	}
}
