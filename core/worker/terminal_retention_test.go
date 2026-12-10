package worker

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

type deliveryRefusalBackend struct{ *deliveryBackend }

func (b *deliveryRefusalBackend) Complete(ctx context.Context, _ string, _ executor.RunResult) error {
	b.reports.Add(1)
	_ = b.held(ctx)
	return errors.New("delivery result unknown")
}
func TestTerminalDeliveryWorkspaceRetention(t *testing.T) {
	w, b := deliveryLoop(t, true, false)
	root := t.TempDir()
	p := &dispositionGuardProvider{wfMockProvisioner: wfMockProvisioner{rootDir: root}}
	w.provisioner = p
	w.reporter = &deliveryRefusalBackend{b}
	store := newResumeMockCheckpointStore()
	w.SetCheckpointStore(store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	deliveryEntry(t, b)
	if handles := w.snapshotHandles(); len(handles) != 1 || handles[0].CanCleanup() {
		t.Error("unconfirmed delivery acquired cleanup authority")
	}
	cancel()
	b.unblock()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), b.lease.TaskID) {
			t.Errorf("unknown delivery omitted task error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("unknown delivery did not drain")
	}
	if p.cleanedUp != 0 || store.count() != 1 {
		t.Errorf("unconfirmed delivery removed recovery material: cleanup=%d checkpoints=%d", p.cleanedUp, store.count())
	}
	if _, err := os.Stat(root); err != nil {
		t.Error("unconfirmed delivery removed workspace root")
	}
	if b.reports.Load() != 1 {
		t.Error("unconfirmed delivery retried terminal report")
	}
}
func TestTerminalDeliveryHookAndRunErrorsPreserved(t *testing.T) {
	w, b := deliveryLoop(t, false, false)
	w.reporter = &deliveryRefusalBackend{b}
	cause := errors.New("hook sentinel")
	w.SetTerminalReportRefusedHook(func(string, executor.TerminalReportError) error { return cause })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	deliveryEntry(t, b)
	cancel()
	b.unblock()
	select {
	case err := <-done:
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), b.lease.TaskID) {
			t.Errorf("delivery Run error erased hook cause or task identity: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("hook error did not drain")
	}
}

// The cleanup pipeline is deliberately attempted before the report returns.
// Its checkpoint guard must stop this early attempt, even with live authority.
type deliveryCleanupProvider struct {
	terminalManagedProvider
	removals int
}

func (p *deliveryCleanupProvider) Cleanup(_ context.Context, ws *executor.Workspace) error {
	p.removals++
	return os.RemoveAll(ws.RootDir)
}
func TestTerminalDeliveryLiveCleanupAttemptRetainsMaterial(t *testing.T) {
	h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer h.Retire()
	root := t.TempDir()
	material := root + "/evidence"
	if err := os.WriteFile(material, []byte("recovery evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	p := &deliveryCleanupProvider{}
	ws := &executor.Workspace{RootDir: root}
	scoped := &leaseWorkspaceProvisioner{provider: p, handle: h, workspace: ws}
	store := newResumeMockCheckpointStore()
	if err := store.SaveCheckpoint(context.Background(), terminalCheckpoint(h.binding.TaskID, h.binding.Lease.Token, root)); err != nil {
		t.Fatal(err)
	}
	w := &WorkerLoop{leaseWorkspace: scoped, provisioner: guardProvisioner(scoped, h), checkpointStore: guardedCheckpoints{store: store, handle: h}}
	entered, release := make(chan struct{}), make(chan struct{})
	backend := &reportBackend{report: func(string, string) error { close(entered); <-release; return nil }}
	finalizer := executor.NewRunFinalizer(h.Context(), executor.RunFinalizerConfig{Lease: executor.TaskLease{Run: fixtureRun(h.binding.Lease.Token, "1"), LeaseGeneration: "1", TaskID: h.binding.TaskID, LeaseToken: h.binding.Lease.Token}, Source: guardTaskSource(backend, h), Admission: h, Provisioner: w.provisioner, Checkpoints: w.checkpointStore})
	finalizer.SetWorkspace(ws)
	request := executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportComplete, Result: executor.RunResult{Success: true}}}
	reported := make(chan error, 1)
	go func() { reported <- finalizer.Finalize(h.Context(), request) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("prepared report not entered")
	}
	attemptedCleanup := make(chan error, 1)
	go func() { attemptedCleanup <- finalizer.Finalize(h.Context(), request) }()
	if _, err := os.Stat(material); err != nil || p.removals != 0 {
		t.Errorf("live unconfirmed delivery removed workspace material: stat=%v removals=%d", err, p.removals)
	}
	if store.count() != 1 {
		t.Error("live unconfirmed delivery removed checkpoint")
	}
	close(release)
	if err := <-reported; err != nil {
		t.Fatal(err)
	}
	if err := <-attemptedCleanup; err != nil {
		t.Errorf("cleanup attempt: %v", err)
	}
	if _, err := os.Stat(material); !os.IsNotExist(err) || p.removals != 1 || store.count() != 0 {
		t.Errorf("confirmed delivery did not exercise real cleanup: stat=%v removals=%d checkpoints=%d", err, p.removals, store.count())
	}
}
