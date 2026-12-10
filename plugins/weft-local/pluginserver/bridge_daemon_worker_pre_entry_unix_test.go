//go:build unix

package pluginserver

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type preEntryBarrierProvisioner struct {
	executor.LeaseWorkspaceProvisioner
	ready chan *executor.Workspace
}

func (p preEntryBarrierProvisioner) ScopeManagedLease(ref executor.LeaseRef, heartbeat time.Duration, now time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, heartbeat, now)
	return preEntryBarrierProvisioner{LeaseWorkspaceProvisioner: scoped, ready: p.ready}, err
}

func (p preEntryBarrierProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err != nil {
		return nil, err
	}
	p.ready <- ws
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestManagedWorkerRecoversExpiredPreEntryGrant(t *testing.T) {
	f := newConcurrencyFixture(t)
	ctx := t.Context()
	managed, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, SourceRoot: f.source})
	if err != nil {
		t.Fatal(err)
	}
	scoped, ok := managed.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		t.Fatal("managed provisioner cannot capture a lease")
	}
	barrier := preEntryBarrierProvisioner{LeaseWorkspaceProvisioner: scoped, ready: make(chan *executor.Workspace, 1)}
	id := worker.WorkerIdentity{WorkerID: "pre-entry-worker", Engines: []string{concurrencyFixtureEngine}, MaxParallel: 1, Labels: map[string]string{
		worker.ProjectRootLabel:                       f.source,
		daemonproto.ExternalEffectWorkspaceKindLabel:  daemonproto.ExternalEffectWorkspaceManaged,
		daemonproto.ExternalEffectRuntimeLocatorLabel: f.base,
	}}
	if _, err := f.bridge.Register(ctx, id); err != nil {
		t.Fatal(err)
	}
	task := f.create("expired before engine entry")
	f.enqueue(task)
	old, err := f.bridge.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var engineEntered bool
	engine := schedulerOwnedHoldingEngine{ready: func() error {
		engineEntered = true
		return errors.New("engine crossed the pre-entry barrier")
	}}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	gates := &concurrencyGates{}
	run := worker.NewRunOnceExecutor(worker.RunOnceConfig{
		Reporter: f.bridge, Locker: f.bridge, LockerID: id.WorkerID,
		Provisioner: barrier, EngineFactory: factory, Gates: gates,
		Workflow: worker.NewWorkflowRunner(f.bridge, factory, barrier, gates),
	})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	joined := make(chan struct{})
	defer func() { cancel(); <-joined }()
	go func() {
		defer close(joined)
		_, err := run.RunOnce(runCtx, worker.RunInput{Lease: *old, Authority: f.bridge, RenewalCadence: time.Second, NextSequence: 1})
		done <- err
	}()
	var ws *executor.Workspace
	select {
	case ws = <-barrier.ready:
	case err := <-done:
		t.Fatalf("worker stopped before pre-entry provisioning: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("managed pre-entry barrier not reached")
	}
	entries, err := executor.DiscoverManagedWorktrees(ctx, f.base, f.source)
	if err != nil || len(entries) != 1 || entries[0].Err != nil || entries[0].Record == nil {
		t.Fatalf("missing provisioned worktree record: %v, %v", entries, err)
	}
	record := entries[0].Record
	if record.RootDir != ws.RootDir || record.ExternalEffect == nil || record.ExternalEffect.Status != "unstarted" {
		t.Fatal("managed worktree was not parked before pending")
	}
	f.bridge.clock.advance(concurrencyLeaseDuration + time.Second)
	cancel()
	if err := concurrencyWait(t, done, "expired pre-entry worker did not join"); err == nil {
		t.Fatal("expired pre-entry worker reported success")
	}
	if engineEntered {
		t.Fatal("expired predecessor entered the engine")
	}

	// A differently routed poll exercises the same owner sweep without taking
	// the successor, so the durable decision is visible before re-grant.
	probe := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), id.WorkerID, f.source, []string{"unmatched"})
	if err := probe.ConfigureLeaseClock(time.Minute, f.bridge.clock.read); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.LeaseTask(ctx); !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("pre-entry reconciliation poll: %v", err)
	}
	var state, reason string
	if err := f.store.DB().QueryRow(`SELECT external_effect_recovery_state,COALESCE(external_effect_recovery_reason,'')
		FROM task_queue WHERE id=?`, old.LeaseToken).Scan(&state, &reason); err != nil || state != "pre_entry_verified" {
		t.Fatalf("pre-entry recovery = %s/%s, want pre_entry_verified: %v", state, reason, err)
	}
	entries, err = executor.DiscoverManagedWorktrees(ctx, f.base, f.source)
	if err != nil || len(entries) != 1 || entries[0].Record == nil || !entries[0].Record.EntryClosed || !entries[0].Record.PreEntryDiscardVerified() {
		t.Fatalf("owner did not close and verify the original record: %v, %v", entries, err)
	}
	next, err := f.bridge.LeaseTask(ctx)
	if err != nil || next.LeaseToken != old.LeaseToken || next.Run.RunID != old.Run.RunID ||
		next.LeaseGeneration == old.LeaseGeneration || next.Run.Attempt != old.Run.Attempt+1 {
		t.Fatalf("pre-entry recovery did not grant exactly the next attempt: %+v, %v", next, err)
	}
	if another, err := f.bridge.LeaseTask(ctx); another != nil || !errors.Is(err, executor.ErrNoTasks) {
		t.Fatalf("unexpected second successor: %+v, %v", another, err)
	}
	if err := pruneWorkerWorkspaces(ctx, f.store, f.source, f.runtime, f.bridge.clock.read()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record.RootDir); !os.IsNotExist(err) {
		t.Fatalf("old closed worktree survived pruning: %v", err)
	}
	if branch := pruneGit(t, f.source, "branch", "--list", record.Branch); branch != "" {
		t.Fatalf("old closed branch survived pruning: %q", branch)
	}
	var proofs int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM external_effect_pre_entry_decisions").Scan(&proofs); err != nil || proofs != 0 {
		t.Fatalf("pre-entry proof rows = %d, want zero: %v", proofs, err)
	}
}
