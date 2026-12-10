//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestPoolDirtyResultRetainsUnsettledWorkspace(t *testing.T) {
	for _, name := range []string{"flat", "workflow"} {
		t.Run(name, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			if name == "flat" {
				f.lease.Workflow = nil
			}
			f.lease.LeaseTimeout = 5 * time.Minute
			var root string
			engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
				root = ws.RootDir
				drain := executor.AttemptDrainFromContext(ctx)
				if err := drain.Register(ctx, "launch"); err != nil {
					return gate.StageOutput{}, err
				}
				if err := drain.Finished(ctx, execproc.ProcessEvidence{Nonce: "launch", Joined: true, DrainKnown: true}); err != nil {
					return gate.StageOutput{}, err
				}
				return gate.StageOutput{}, os.WriteFile(filepath.Join(root, "dirty"), []byte("retained"), 0600)
			})
			backend := &poolEffectBackend{}
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			gates := approvingGates()
			runner := NewRunOnceExecutor(RunOnceConfig{Workflow: NewWorkflowRunner(backend, factory, f.provider, gates), Reporter: backend, Provisioner: f.provider, EngineFactory: factory, Gates: gates})
			out, err := runner.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
			var recovery *executor.WorkspaceResultRecoveryError
			trace := backend.trace.snapshot()
			if !errors.As(err, &recovery) || out.Terminal.Attempted || slices.Contains(trace, "complete") || slices.Contains(trace, "fail") || slices.Contains(trace, "escalate") {
				t.Fatalf("pool dirty result changed: receipt=%+v reports=%v err=%v", out.Terminal, trace, err)
			}
			writes, err := os.ReadFile(filepath.Join(root, "dirty"))
			if err != nil || string(writes) != "retained" {
				t.Fatalf("pool tree lost: %q %v", writes, err)
			}
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(root), "record.json"))
			if err != nil {
				t.Fatal(err)
			}
			var record executor.WorktreeRecord
			if err := json.Unmarshal(raw, &record); err != nil || record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
				t.Fatalf("workspace never held: disposition=%s err=%v", record.RecoveryDisposition, err)
			}
		})
	}
}
