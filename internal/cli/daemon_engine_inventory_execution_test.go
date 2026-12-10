//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/executor/executortest"
)

type inventoryLeaseBackend struct {
	resolutionPoolReporter
	next      atomic.Int32
	completed chan string
	failures  chan string
}

func (b *inventoryLeaseBackend) LeaseTask(context.Context) (*executor.TaskLease, error) {
	n := b.next.Add(1)
	if n > 3 {
		return nil, executor.ErrNoTasks
	}
	id := fmt.Sprintf("item-%d", n)
	token := fmt.Sprintf("private-lease-%d", n)
	return &executor.TaskLease{Run: executor.RunBinding{RunID: id, Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: token, Generation: "epoch"}}, TaskID: id, LeaseToken: token, LeaseGeneration: "epoch", RequiredEngine: "pi", LeaseTimeout: time.Minute, TaskSpec: []byte(`{"task":{"id":"` + id + `","description":"opaque work"}}`)}, nil
}
func (b *inventoryLeaseBackend) Complete(_ context.Context, id string, _ executor.RunResult) error {
	b.completed <- id
	return nil
}
func (b *inventoryLeaseBackend) Fail(_ context.Context, _ string, reason string) error {
	b.failures <- reason
	return nil
}

type inventoryBarrierEngine struct {
	executor.RuntimeEngine
	started chan string
	release <-chan struct{}
}

func (e inventoryBarrierEngine) Execute(ctx context.Context, lease executor.TaskLease, workspace *executor.Workspace) (gate.StageOutput, error) {
	e.started <- lease.TaskID
	select {
	case <-e.release:
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
	return e.RuntimeEngine.Execute(ctx, lease, workspace)
}

func TestWorkerNamedOnlyBuiltinUsesLeaseCapacity(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "fixture-engine")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ncat >/dev/null\n"+executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))), 0700); err != nil {
		t.Fatal(err)
	}
	old := engineLookPath
	engineLookPath = func(string) (string, error) { return binary, nil }
	t.Cleanup(func() { engineLookPath = old })
	setup, err := prepareWorkerExecution(t.Context(), inventoryWorkerConfig(), t.TempDir(), "fixture-worker", executor.VerbosityQuiet)
	if err != nil {
		t.Fatal(err)
	}
	if setup.identity.MaxParallel != 2 || len(setup.identity.Engines) != 1 || setup.identity.Engines[0] != "declared" {
		t.Fatalf("named-only builtin changed worker inventory: %+v", setup.identity)
	}
	backend := &inventoryLeaseBackend{completed: make(chan string, 3), failures: make(chan string, 3)}
	started := make(chan string, 3)
	release := make(chan struct{})
	factory := buildEngineFactoryFromRegistry(setup.registry)
	wrapped := func(name string) (executor.RuntimeEngine, error) {
		engine, err := factory(name)
		if err != nil {
			return nil, err
		}
		return inventoryBarrierEngine{RuntimeEngine: engine, started: started, release: release}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	loop := worker.NewWorkerLoop(backend, backend, backend, wrapped, inventoryLeaseProvisioner{root: t.TempDir()}, nil, setup.identity, setup.identity.MaxParallel, time.Millisecond, time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("worker did not stop")
		}
	}()
	for range 2 {
		select {
		case <-started:
		case reason := <-backend.failures:
			t.Fatal(reason)
		case <-ctx.Done():
			t.Fatal("two named-only leases did not start")
		}
	}
	if backend.next.Load() != 2 {
		t.Fatalf("worker leased past MaxParallel: %d", backend.next.Load())
	}
	close(release)
	for range 3 {
		select {
		case <-backend.completed:
		case reason := <-backend.failures:
			t.Fatal(reason)
		case <-ctx.Done():
			t.Fatal("named-only builtin did not execute fake adapter")
		}
	}
}

func (*inventoryLeaseBackend) Register(context.Context, worker.WorkerIdentity) (worker.RegisterResponse, error) {
	return worker.RegisterResponse{Accepted: true, HeartbeatInterval: 10 * time.Second}, nil
}
func (*inventoryLeaseBackend) Heartbeat(context.Context) (worker.HeartbeatResponse, error) {
	return worker.HeartbeatResponse{OK: true}, nil
}
func (*inventoryLeaseBackend) Close() error { return nil }
