package worker

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// registrationScript answers each Register call from a fixed list and reports
// every answer it gave. Heartbeats are healthy.
type registrationScript struct {
	answers  []error
	calls    atomic.Int32
	answered chan int
}

func (s *registrationScript) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	n := int(s.calls.Add(1))
	err := s.answers[min(n, len(s.answers))-1]
	s.answered <- n
	if err != nil {
		return RegisterResponse{}, err
	}
	return RegisterResponse{Accepted: true, HeartbeatInterval: time.Hour}, nil
}
func (*registrationScript) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}
func (*registrationScript) Close() error { return nil }

type registrationIdleQueue struct{ polled chan struct{} }

func (q registrationIdleQueue) LeaseTask(context.Context) (*executor.TaskLease, error) {
	select {
	case q.polled <- struct{}{}:
	default:
	}
	return nil, executor.ErrNoTasks
}

func registrationAwait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("hang watchdog: %s", what)
		var zero T
		return zero
	}
}

// The poll interval is an hour, so only the loop's wake channel or its context
// can end a registration wait: the test, never a timer, decides when the retry
// happens.
func registrationLoop(script *registrationScript) (*WorkerLoop, registrationIdleQueue) {
	queue := registrationIdleQueue{polled: make(chan struct{}, 1)}
	return NewWorkerLoop(queue, &wfMockBackend{}, script, nil, nil, nil, WorkerIdentity{WorkerID: "worker"}, 1, time.Hour, time.Hour), queue
}

func TestRunRetriesBusyFirstRegistration(t *testing.T) {
	busy := fmt.Errorf("%w: CONFLICT: registration preparation expired; retry", executor.ErrRegistrationBusy)
	script := &registrationScript{answers: []error{busy, nil}, answered: make(chan int, 4)}
	loop, queue := registrationLoop(script)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	if n := registrationAwait(t, script.answered, "first registration"); n != 1 {
		t.Fatalf("first answer came from call %d", n)
	}
	loop.runs.wake <- struct{}{} // Release the wait the busy answer started.
	select {
	case n := <-script.answered:
		if n != 2 {
			t.Fatalf("retry answer came from call %d", n)
		}
	case err := <-done:
		t.Fatalf("a busy first registration ended the loop instead of being retried: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("hang watchdog: registration retry")
	}
	registrationAwait(t, queue.polled, "first poll after the accepted registration")
	cancel()
	if err := registrationAwait(t, done, "loop exit"); err != nil {
		t.Fatalf("loop exit after an accepted retry: %v", err)
	}
	if n := script.calls.Load(); n != 2 {
		t.Fatalf("registration calls = %d, want 2", n)
	}
}

func TestRunReturnsFinalFirstRegistrationErrorAtOnce(t *testing.T) {
	for _, final := range []error{
		errors.New("INTERNAL: cannot establish worker lease release"),
		errors.New("CONFLICT: worker identity change requires draining leases; release and retry"),
	} {
		t.Run(final.Error(), func(t *testing.T) {
			script := &registrationScript{answers: []error{final, nil}, answered: make(chan int, 4)}
			loop, _ := registrationLoop(script)
			done := make(chan error, 1)
			go func() { done <- loop.Run(t.Context()) }()
			// No wake is sent: a wait here would last the hour-long poll interval.
			if err := registrationAwait(t, done, "final registration error"); !errors.Is(err, final) {
				t.Fatalf("loop returned %v, want the registration error", err)
			}
			if n := script.calls.Load(); n != 1 {
				t.Fatalf("registration calls = %d, want 1", n)
			}
		})
	}
}

func TestRunBusyRegistrationWaitEndsWithLoopContext(t *testing.T) {
	busy := fmt.Errorf("%w: CONFLICT: worker requests active; retry registration", executor.ErrRegistrationBusy)
	script := &registrationScript{answers: []error{busy}, answered: make(chan int, 4)}
	loop, _ := registrationLoop(script)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	registrationAwait(t, script.answered, "first registration")
	cancel()
	if err := registrationAwait(t, done, "loop exit on cancellation"); err != nil {
		t.Fatalf("cancelled registration wait returned %v, want a clean stop", err)
	}
	if n := script.calls.Load(); n != 1 {
		t.Fatalf("registration calls = %d, want 1", n)
	}
}
