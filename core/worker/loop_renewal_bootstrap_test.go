package worker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type initialLoopBackend struct {
	*lossLoopBackend
	cadence           time.Duration
	renewals          atomic.Int32
	acknowledged      atomic.Bool
	earlyEffect       atomic.Bool
	completed         atomic.Int32
	controllerCadence atomic.Int64
}

func (b *initialLoopBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{Accepted: true, HeartbeatInterval: b.cadence}, nil
}

// Hold the heartbeat reply until the execution retires, so this initial
// admission guard is independent of the separately tested rolling RPC budget.
func (b *initialLoopBackend) Heartbeat(ctx context.Context) (HeartbeatResponse, error) {
	select {
	case <-b.finished:
		return HeartbeatResponse{OK: true}, nil
	case <-ctx.Done():
		return HeartbeatResponse{}, context.Cause(ctx)
	}
}
func (b *initialLoopBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	if b.renewals.Add(1) == 1 {
		timer := time.NewTimer(5 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return LeaseRenewal{}, context.Cause(ctx)
		case <-timer.C:
		}
	}
	now := time.Now().UTC()
	b.acknowledged.Store(true)
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
}
func (b *initialLoopBackend) checkEffect() {
	if !b.acknowledged.Load() {
		b.earlyEffect.Store(true)
	}
}
func (b *initialLoopBackend) AckTask(ctx context.Context, _ string) error {
	b.checkEffect()
	if h, ok := ctx.Value(leaseHandleKey{}).(*LeaseHandle); ok {
		h.mu.Lock()
		c := h.renewal
		h.mu.Unlock()
		if c != nil {
			b.controllerCadence.Store(int64(c.cadence))
		}
	}
	return nil
}
func (b *initialLoopBackend) Complete(context.Context, string, executor.RunResult) error {
	b.checkEffect()
	b.completed.Add(1)
	return nil
}

type initialLoopProvisioner struct {
	executor.Provisioner
	backend *initialLoopBackend
}

func (p initialLoopProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.backend.checkEffect()
	return p.Provisioner.Provision(ctx, opts)
}

func TestWorkerLoopInitialRenewalDelayedAdmission(t *testing.T) {
	for _, cadence := range []time.Duration{time.Millisecond, 30 * time.Second} {
		t.Run(cadence.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			backend := &initialLoopBackend{cadence: cadence, lossLoopBackend: &lossLoopBackend{leases: []*executor.TaskLease{{Run: fixtureRun("row", "1"), TaskID: "task-b", ExecutionID: "execution", LeaseToken: "row", LeaseGeneration: "1", LeaseTimeout: 5 * time.Minute, RequiredEngine: "engine"}}, finished: make(chan struct{})}}
			engineEntered := make(chan struct{})
			loop := NewWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
				backend.checkEffect()
				return pollingPositiveEngine{healthy: engineEntered}, nil
			}, initialLoopProvisioner{Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, backend: backend}, &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				return &gate.RunResult{Accepted: true}, nil
			}}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			losses := make(chan executor.LeaseLoss, 4)
			loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
				select {
				case losses <- loss:
				default:
				}
			})
			done := make(chan error, 1)
			go func() { done <- loop.Run(ctx) }()
			defer func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(10 * time.Second):
					t.Error("initial admission worker did not drain")
				}
			}()
			select {
			case loss := <-losses:
				t.Fatalf("admission refused before execution: %s", loss.Reason)
			case <-backend.finished:
				if backend.completed.Load() != 1 {
					t.Fatalf("admission refused before execution: completed reports=%d", backend.completed.Load())
				}
			case <-time.After(15 * time.Second):
				t.Fatal("initial admission did not complete")
			}
			if backend.earlyEffect.Load() {
				t.Fatal("execution effect preceded initial renewal acknowledgment")
			}
			if backend.renewals.Load() != 1 {
				t.Fatalf("initial admission RPCs=%d, want one", backend.renewals.Load())
			}
			loop.runs.mu.Lock()
			savedCadence := loop.runs.cadence
			loop.runs.mu.Unlock()
			if savedCadence != cadence || time.Duration(backend.controllerCadence.Load()) != cadence {
				t.Fatalf("registered cadence changed: saved=%s controller=%s want=%s", savedCadence, time.Duration(backend.controllerCadence.Load()), cadence)
			}
			select {
			case <-engineEntered:
			default:
				t.Fatal("initial admission never reached the engine")
			}
		})
	}
}
