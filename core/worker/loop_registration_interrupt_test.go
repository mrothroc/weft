package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// interruptOnRegisterLifecycle cancels the caller's context from inside
// Register through a test-controlled hook, then reports the resulting context
// error exactly as a real lifecycle would when its in-flight RPC is cancelled.
type interruptOnRegisterLifecycle struct {
	onRegister func()
	resultErr  error
	closeCalls atomic.Int32
}

func (l *interruptOnRegisterLifecycle) Register(ctx context.Context, _ WorkerIdentity) (RegisterResponse, error) {
	if l.onRegister != nil {
		l.onRegister()
	}
	if l.resultErr != nil {
		return RegisterResponse{}, l.resultErr
	}
	return RegisterResponse{}, ctx.Err()
}

func (*interruptOnRegisterLifecycle) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}

func (l *interruptOnRegisterLifecycle) Close() error {
	l.closeCalls.Add(1)
	return nil
}

// errorOnRegisterLifecycle fails Register with a fixed error and never touches
// the caller's context.
type errorOnRegisterLifecycle struct {
	err        error
	closeCalls atomic.Int32
}

func (l *errorOnRegisterLifecycle) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{}, l.err
}

func (*errorOnRegisterLifecycle) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}

func (l *errorOnRegisterLifecycle) Close() error {
	l.closeCalls.Add(1)
	return nil
}

func interruptRegistrationLoop(lifecycle WorkerLifecycle) *WorkerLoop {
	queue := registrationIdleQueue{polled: make(chan struct{}, 1)}
	return NewWorkerLoop(queue, &wfMockBackend{}, lifecycle, nil, nil, nil,
		WorkerIdentity{WorkerID: "registration-interrupt"}, 1, time.Hour, time.Hour)
}

// A caller cancellation that lands while Register is in flight is an ordinary
// shutdown: Run returns nil, and Close is called exactly once so a registration
// the provider may have recorded is released the same way the drain path does.
func TestRunCallerCancellationDuringRegistrationIsCleanShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lifecycle := &interruptOnRegisterLifecycle{}
	lifecycle.onRegister = cancel

	if err := interruptRegistrationLoop(lifecycle).Run(ctx); err != nil {
		t.Fatalf("Run returned %v, want a clean nil shutdown", err)
	}
	if got := lifecycle.closeCalls.Load(); got != 1 {
		t.Fatalf("lifecycle Close calls = %d, want exactly 1", got)
	}
}

// A non-context Register failure with a live caller context is returned
// unchanged; the cancellation carve-out must not swallow real errors.
func TestRunReturnsNonContextRegistrationErrorWithLiveContext(t *testing.T) {
	want := errors.New("transport closed")
	lifecycle := &errorOnRegisterLifecycle{err: want}

	err := interruptRegistrationLoop(lifecycle).Run(t.Context())
	if !errors.Is(err, want) {
		t.Fatalf("Run returned %v, want the registration error %v", err, want)
	}
	if got := lifecycle.closeCalls.Load(); got != 0 {
		t.Fatalf("lifecycle Close calls = %d, want 0 on an ordinary failure", got)
	}
}

// The cancellation carve-out never masks a real failure: a non-context error is
// returned unchanged even when the caller's context is already done.
func TestRunReturnsNonContextRegistrationErrorWithCancelledContext(t *testing.T) {
	want := errors.New("transport closed")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lifecycle := &interruptOnRegisterLifecycle{onRegister: cancel, resultErr: want}

	err := interruptRegistrationLoop(lifecycle).Run(ctx)
	if !errors.Is(err, want) {
		t.Fatalf("Run returned %v, want the registration error %v", err, want)
	}
	if got := lifecycle.closeCalls.Load(); got != 0 {
		t.Fatalf("lifecycle Close calls = %d, want 0 when a real error is returned", got)
	}
}

// A context.DeadlineExceeded produced by an inner bounded context (a headless
// startup deadline) while the caller's own context is live must still surface
// as an error: only the caller's cancellation makes registration a clean stop.
func TestRunReturnsInnerDeadlineRegistrationErrorWithLiveContext(t *testing.T) {
	lifecycle := &errorOnRegisterLifecycle{err: context.DeadlineExceeded}

	err := interruptRegistrationLoop(lifecycle).Run(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run returned %v, want context.DeadlineExceeded", err)
	}
	if got := lifecycle.closeCalls.Load(); got != 0 {
		t.Fatalf("lifecycle Close calls = %d, want 0 for an inner deadline", got)
	}
}
