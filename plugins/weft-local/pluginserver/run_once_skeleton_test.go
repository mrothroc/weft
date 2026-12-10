//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
)

type skeletonEngine struct{ calls *atomic.Int32 }

func (e skeletonEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	return gate.StageOutput{}, nil
}
func TestRunOnceRealLocalLeaseOneState(t *testing.T) {
	f := newConcurrencyFixture(t)
	id := f.create("one-state seam")
	identity := worker.WorkerIdentity{WorkerID: "seam-worker", Engines: []string{"codex"}, MaxParallel: 1, Labels: map[string]string{worker.ProjectRootLabel: f.source}}
	f.enqueueWithWorkspaceAndEngine(id, executor.ModeWorktree, identity.Engines[0])
	registration, err := f.bridge.Register(t.Context(), identity)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := f.bridge.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	lease.Workflow = &executor.WorkflowSpec{ProcessYAML: `process: {name: one}
initial: in_progress
states:
 - {name: in_progress, terminal: true, terminal_kind: success}
`, StartState: "in_progress", TargetState: "in_progress"}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, SourceRoot: f.source})
	if err != nil {
		t.Fatal(err)
	}
	var calls, releases atomic.Int32
	run := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: f.bridge, Provisioner: provider, EngineFactory: func(string) (executor.RuntimeEngine, error) { return skeletonEngine{&calls}, nil }, Locker: f.bridge, LockerID: "seam-worker"})
	go func() {
		select {
		case committed := <-f.bridge.committed:
			close(committed.Release)
		case <-t.Context().Done():
		}
	}()
	observation, err := run.RunOnce(t.Context(), worker.RunInput{Lease: *lease, Authority: f.bridge, RenewalCadence: registration.HeartbeatInterval, NextSequence: 1, Release: func() { releases.Add(1) }})
	if err != nil {
		t.Fatalf("direct seam failed: %v", err)
	}
	f.bridge.mu.Lock()
	journal := append([]concurrencyWire(nil), f.bridge.journal...)
	f.bridge.mu.Unlock()
	terminals := 0
	var result executor.RunResult
	for _, wire := range journal {
		if wire.Method == daemonproto.MethodWorkerComplete {
			terminals++
			var p daemonproto.WorkerCompleteParams
			if err := json.Unmarshal(wire.Params, &p); err != nil {
				t.Fatal(err)
			}
			result = p.Result
		}
	}
	if terminals != 1 || result.WorkspaceResultRef == nil || !observation.Terminal.Confirmed {
		t.Fatalf("one confirmed provider report/named result missing: terminals=%d ref=%v observation=%+v", terminals, result.WorkspaceResultRef, observation)
	}
	if err := executor.ValidateWorkspaceResultRef(t.Context(), result.WorkspaceResultRef); err != nil {
		t.Fatalf("named result not retained: %v", err)
	}
	if f.task(id).Status != "completed" || releases.Load() != 1 || calls.Load() != 0 {
		t.Fatalf("public terminal result/retirement mismatch: task=%s release=%d engine=%d", f.task(id).Status, releases.Load(), calls.Load())
	}
	if time.Since(observation.RunStartedAt) > time.Minute {
		t.Fatal("invocation start missing")
	}
}
