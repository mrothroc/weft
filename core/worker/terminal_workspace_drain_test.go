package worker

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type terminalManagedProvider struct {
	wfMockProvisioner
	managed executor.LeaseWorkspaceProvisioner
	entered chan struct{}
	release chan struct{}
	writes  atomic.Int32
}

func (p *terminalManagedProvider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	var err error
	p.managed, err = p.managed.ScopeManagedLease(ref, cadence, anchor)
	return p, err
}
func (p *terminalManagedProvider) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.managed.Provision(ctx, opts)
	if ws != nil {
		p.rootDir = ws.RootDir
	}
	return ws, err
}
func (p *terminalManagedProvider) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	if p.managed == nil {
		return p.wfMockProvisioner.Cleanup(ctx, ws)
	}
	p.cleanedUp++
	return p.managed.Cleanup(ctx, ws)
}
func (*terminalManagedProvider) VerifiesTeardown() {}
func (p *terminalManagedProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, disposition string) error {
	if p.managed == nil {
		return nil
	}
	return p.managed.RecordWorkspaceDisposition(ctx, ws, disposition)
}
func (p *terminalManagedProvider) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, now time.Time) error {
	if p.writes.Add(1) == 2 {
		close(p.entered)
		<-p.release
	}
	if p.managed == nil {
		return nil
	}
	return p.managed.RecordWorkspaceRenewal(ctx, ws, ref, now)
}
func TestTerminalDeliveryBlockedRecorderRetainsUntilDrain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	lease := terminalLease()
	lease.Workflow = nil
	lease.TaskID = "sink-drain-task"
	lease.ExecutionID = "sink-drain-run"
	lease.Contract.ExecutionTimeout = 0
	b := &deliveryRenewalBackend{deliveryBackend: &deliveryBackend{lease: lease, entered: make(chan context.Context, 1), release: make(chan struct{}), closed: make(chan struct{})}, rolling: make(chan struct{}), rollingRelease: make(chan struct{}), cadence: time.Second}
	close(b.rollingRelease)
	root := t.TempDir()
	p := &terminalManagedProvider{managed: newGuardContractManagedProvider(t), wfMockProvisioner: wfMockProvisioner{rootDir: root}, entered: make(chan struct{}), release: make(chan struct{})}
	engineEntered, engineRelease := make(chan struct{}), make(chan struct{})
	w := NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) {
		return workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			close(engineEntered)
			select {
			case <-engineRelease:
				return gate.StageOutput{}, nil
			case <-ctx.Done():
				return gate.StageOutput{}, ctx.Err()
			}
		}), nil
	}, p, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	if _, ok := awaitEvent(t, engineEntered); !ok {
		close(p.release)
		t.Fatal("managed engine not entered")
	}
	root = p.rootDir
	h := w.snapshotHandles()[0]
	renewed := make(chan error, 1)
	go func() { renewed <- h.renewal.renew(false, false) }()
	if _, ok := awaitEvent(t, p.entered); !ok {
		close(p.release)
		t.Fatal("physical recorder never entered")
	}
	close(engineRelease)
	// Reporting joins only the acknowledged authority RPC, even while physical
	// evidence is held. Teardown must still wait or return a retention failure.
	if _, ok := awaitEvent(t, b.entered); !ok {
		close(p.release)
		t.Fatal("physical recorder prevented terminal report admission")
	}
	b.unblock()
	cancel()
	if _, ok := awaitEvent(t, renewed); !ok {
		close(p.release)
		t.Fatal("physical recorder withheld successful authority acknowledgment")
	}
	if loss := h.LossError(); loss != nil {
		t.Errorf("optional physical recorder revoked confirmed terminal outcome: %v", loss)
	}
	// The writer is still held here, so a run that waits for it never returns.
	_, returned := awaitEvent(t, done)
	if !returned {
		t.Error("physical writer withheld bounded run return")
	}
	if b.reports.Load() != 1 {
		t.Errorf("accepted terminal report missing: %d", b.reports.Load())
	}
	if _, err := os.Stat(root); err != nil || p.cleanedUp != 0 {
		t.Error("unjoined recorder allowed destructive workspace cleanup")
	}
	close(p.release)
	if !returned {
		if _, ok := awaitEvent(t, done); !ok {
			t.Error("worker failed to drain after writer joined")
		}
	}
	if _, ok := awaitEvent(t, b.closed); !ok {
		t.Error("worker transport was not closed after execution drain")
	}
}
