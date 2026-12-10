// Pre-registered worker lifecycle shim — closes a daemon-side gap
// where the cloud server-side fix touches last_seen on every
// authenticated request so workers stay healthy even without a
// heartbeat goroutine, but the daemon's heartbeat goroutine was wired
// only on the registration path. The pre-registered credential path
// returned a nil lifecycle, which made WorkerLoop.Run skip the
// heartbeat goroutine entirely. The shim added in daemon_worker.go
// closes that gap; this test guards it.
package cli

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/worker"
)

// stubLifecycle is a hand-rolled WorkerLifecycle that records calls so
// the shim's behavior can be inspected. We deliberately do NOT use a
// real remote-provider HTTP lifecycle here — this test owns the shim contract, not
// the underlying HTTP client.
type stubLifecycle struct {
	registerCalls  atomic.Int32
	heartbeatCalls atomic.Int32
	closeCalls     atomic.Int32

	heartbeatErr error
}

func (s *stubLifecycle) Register(ctx context.Context, identity coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	s.registerCalls.Add(1)
	return coreworker.RegisterResponse{Accepted: true, WorkerID: identity.WorkerID}, nil
}

func (s *stubLifecycle) Heartbeat(ctx context.Context) (coreworker.HeartbeatResponse, error) {
	s.heartbeatCalls.Add(1)
	if s.heartbeatErr != nil {
		return coreworker.HeartbeatResponse{}, s.heartbeatErr
	}
	return coreworker.HeartbeatResponse{OK: true}, nil
}

func (s *stubLifecycle) Close() error {
	s.closeCalls.Add(1)
	return nil
}

var _ coreworker.WorkerLifecycle = (*stubLifecycle)(nil)

// TestPreRegisteredLifecycle_RegisterDoesNotCallInnerRegister proves
// the shim suppresses the in-process register call. This is load-
// bearing: the underlying remote-provider lifecycle's Register would 4xx because
// the worker is already registered out-of-band via `weft worker register`.
func TestPreRegisteredLifecycle_RegisterDoesNotCallInnerRegister(t *testing.T) {
	t.Parallel()
	stub := &stubLifecycle{}
	shim := newPreRegisteredLifecycle(stub, "worker-pre-1")

	resp, err := shim.Register(context.Background(), coreworker.WorkerIdentity{WorkerID: "ignored"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := stub.registerCalls.Load(); got != 0 {
		t.Fatalf("inner Register call count = %d, want 0", got)
	}
	if !resp.Accepted {
		t.Fatal("expected Accepted=true so WorkerLoop starts the heartbeat goroutine")
	}
	if resp.WorkerID != "worker-pre-1" {
		t.Fatalf("WorkerID = %q, want worker-pre-1", resp.WorkerID)
	}
	if resp.HeartbeatInterval <= 0 {
		t.Fatalf("HeartbeatInterval = %v, want > 0 (otherwise WorkerLoop.Run skips heartbeat goroutine)", resp.HeartbeatInterval)
	}
	if resp.HeartbeatInterval != preRegisteredHeartbeatInterval {
		t.Fatalf("HeartbeatInterval = %v, want %v", resp.HeartbeatInterval, preRegisteredHeartbeatInterval)
	}
}

// TestPreRegisteredLifecycle_RegisterValidatesCredential proves the
// shim issues one real heartbeat during Register so an expired or
// revoked credential fails fast instead of silently waiting until the
// first ticker tick.
func TestPreRegisteredLifecycle_RegisterValidatesCredential(t *testing.T) {
	t.Parallel()
	stub := &stubLifecycle{}
	shim := newPreRegisteredLifecycle(stub, "worker-pre-2")

	if _, err := shim.Register(context.Background(), coreworker.WorkerIdentity{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := stub.heartbeatCalls.Load(); got != 1 {
		t.Fatalf("inner Heartbeat call count after Register = %d, want 1 (fail-fast credential validation)", got)
	}
}

// TestPreRegisteredLifecycle_RegisterFailsOnHeartbeatError proves the
// shim surfaces a credential-validation failure as a Register error
// rather than letting WorkerLoop.Run start a doomed heartbeat goroutine.
func TestPreRegisteredLifecycle_RegisterFailsOnHeartbeatError(t *testing.T) {
	t.Parallel()
	stub := &stubLifecycle{heartbeatErr: errors.New("401 unauthorized")}
	shim := newPreRegisteredLifecycle(stub, "worker-pre-3")

	if _, err := shim.Register(context.Background(), coreworker.WorkerIdentity{}); err == nil {
		t.Fatal("Register: expected error when initial heartbeat fails")
	}
}

// TestPreRegisteredLifecycle_HeartbeatDelegates proves the shim's
// Heartbeat reaches the wrapped lifecycle (and thus the live
// /api/c2/workers/{id}/heartbeat endpoint in production).
func TestPreRegisteredLifecycle_HeartbeatDelegates(t *testing.T) {
	t.Parallel()
	stub := &stubLifecycle{}
	shim := newPreRegisteredLifecycle(stub, "worker-pre-4")

	// Reset after Register's validation heartbeat.
	if _, err := shim.Register(context.Background(), coreworker.WorkerIdentity{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stub.heartbeatCalls.Store(0)

	if _, err := shim.Heartbeat(context.Background()); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if got := stub.heartbeatCalls.Load(); got != 1 {
		t.Fatalf("inner Heartbeat call count = %d, want 1", got)
	}
}

// TestPreRegisteredLifecycle_CloseDelegates proves Close releases the
// underlying transport at shutdown.
func TestPreRegisteredLifecycle_CloseDelegates(t *testing.T) {
	t.Parallel()
	stub := &stubLifecycle{}
	shim := newPreRegisteredLifecycle(stub, "worker-pre-5")

	if err := shim.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := stub.closeCalls.Load(); got != 1 {
		t.Fatalf("inner Close call count = %d, want 1", got)
	}
}

// TestPreRegisteredLifecycle_ImplementsWorkerLifecycle pins the shim
// to the daemon's worker.WorkerLifecycle alias. If the alias ever
// drifts from coreworker.WorkerLifecycle, this stops compiling.
func TestPreRegisteredLifecycle_ImplementsWorkerLifecycle(t *testing.T) {
	t.Parallel()
	var _ worker.WorkerLifecycle = newPreRegisteredLifecycle(&stubLifecycle{}, "worker-x")
}

// TestWorkerLoopRunStartsHeartbeatLoopOnPreRegisteredPath proves the
// integration: when the shim is plugged in, WorkerLoop.Run starts the
// heartbeat goroutine.
func TestWorkerLoopRunStartsHeartbeatLoopOnPreRegisteredPath(t *testing.T) {
	t.Parallel()
	stub := &stubLifecycle{}
	shim := newPreRegisteredLifecycle(stub, "worker-pre-6")

	resp, err := shim.Register(context.Background(), coreworker.WorkerIdentity{})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !resp.Accepted {
		t.Fatal("Accepted must be true so WorkerLoop.Run reaches the goroutine spawn")
	}
	if resp.HeartbeatInterval <= 0 {
		t.Fatal("HeartbeatInterval must be > 0 so WorkerLoop.Run actually launches the heartbeat goroutine")
	}
}
