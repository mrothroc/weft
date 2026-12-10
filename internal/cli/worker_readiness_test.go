package cli

import (
	"context"
	"errors"
	"testing"

	coreworker "wefthq.dev/weft/core/worker"
)

// TestReadyAfterRegister_OnReadyOnlyAfterSuccessfulRegister is the child-ordering
// test for the readiness ack. onReady must not run when Register returns an
// error, must not run when the response is not accepted, and must run once
// when registration is accepted. This covers the wrapper directly. It does not
// prove a live cloud 401.
func TestReadyAfterRegister_OnReadyOnlyAfterSuccessfulRegister(t *testing.T) {
	ctx := t.Context()
	var calls int
	ack := func() error {
		calls++
		return nil
	}

	w := newReadyAfterRegister(&fixedRegisterLifecycle{err: errors.New("refresh status 401")}, ack)
	if _, err := w.Register(ctx, coreworker.WorkerIdentity{WorkerID: "w"}); err == nil {
		t.Fatal("expected Register error")
	}
	if calls != 0 {
		t.Fatalf("onReady called %d times on Register error, want 0", calls)
	}

	calls = 0
	w = newReadyAfterRegister(&fixedRegisterLifecycle{resp: coreworker.RegisterResponse{Accepted: false, WorkerID: "w-no"}}, ack)
	resp, err := w.Register(ctx, coreworker.WorkerIdentity{WorkerID: "w-no"})
	if err != nil {
		t.Fatalf("rejected Register: %v", err)
	}
	if resp.Accepted {
		t.Fatal("rejected response must stay unaccepted")
	}
	if calls != 0 {
		t.Fatalf("onReady called %d times when registration was not accepted, want 0", calls)
	}

	calls = 0
	w = newReadyAfterRegister(&fixedRegisterLifecycle{resp: coreworker.RegisterResponse{Accepted: true, WorkerID: "w-ok"}}, ack)
	resp, err = w.Register(ctx, coreworker.WorkerIdentity{WorkerID: "w-ok"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if calls != 1 {
		t.Fatalf("onReady called %d times on accepted registration, want 1", calls)
	}
	if !resp.Accepted || resp.WorkerID != "w-ok" {
		t.Fatalf("Register response not passed through: %+v", resp)
	}
}

// fixedRegisterLifecycle returns a fixed Register result. The ordering test
// does not depend on preRegisteredLifecycle's heartbeat.
type fixedRegisterLifecycle struct {
	resp coreworker.RegisterResponse
	err  error
}

func (r *fixedRegisterLifecycle) Register(context.Context, coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	return r.resp, r.err
}

func (r *fixedRegisterLifecycle) Heartbeat(context.Context) (coreworker.HeartbeatResponse, error) {
	return coreworker.HeartbeatResponse{}, nil
}

func (r *fixedRegisterLifecycle) Close() error { return nil }
