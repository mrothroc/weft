package cli

import (
	"context"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/worker"
)

// readyAfterRegister is the readiness ack for `weft worker start -d`.
//
// The ack must mean "registered". WorkerLoop.Run calls lifecycle.Register before
// the poll loop. Publishing the runtime-registry entry before that call let a
// detached parent report success for a worker that then died on a 401 credential
// refresh. onReady runs only when Register returns no error and the response is
// accepted. A rejected registration (nil error, Accepted false) is still a
// failure: core/worker treats it as "worker registration rejected", so the entry
// must not appear.
type readyAfterRegister struct {
	inner   worker.WorkerLifecycle
	onReady func() error
	startup *headlessStartup
}

func newReadyAfterRegister(inner worker.WorkerLifecycle, onReady func() error) *readyAfterRegister {
	return &readyAfterRegister{inner: inner, onReady: onReady}
}

func (r *readyAfterRegister) Register(ctx context.Context, identity coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	if r.startup != nil && !r.startup.committed.Load() {
		if err := r.startup.check(); err != nil {
			return coreworker.RegisterResponse{}, err
		}
		bounded, cancel := context.WithDeadline(ctx, r.startup.deadline)
		defer cancel()
		ctx = bounded
	}
	resp, err := r.inner.Register(ctx, identity)
	if err != nil || !resp.Accepted {
		return resp, err
	}
	if ctx.Err() != nil {
		return coreworker.RegisterResponse{}, ctx.Err()
	}
	if r.onReady != nil {
		if err := r.onReady(); err != nil {
			return coreworker.RegisterResponse{}, err
		}
	}
	return resp, nil
}

func (r *readyAfterRegister) Heartbeat(ctx context.Context) (coreworker.HeartbeatResponse, error) {
	return r.inner.Heartbeat(ctx)
}

func (r *readyAfterRegister) Close() error {
	return r.inner.Close()
}

var _ worker.WorkerLifecycle = (*readyAfterRegister)(nil)
