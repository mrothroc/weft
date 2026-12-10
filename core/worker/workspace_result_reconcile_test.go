//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

type resultReconcileGates struct{ run func() }

func (g resultReconcileGates) RunGates(ctx context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	g.run()
	return workerAcceptingGateRunner{}.RunGates(ctx, names, output)
}
func TestWorkflowResultReconcilesRecordingFailure(t *testing.T) {
	testResultReconcilesRecordingFailure(t, true)
}
func TestFlatResultReconcilesRecordingFailure(t *testing.T) {
	testResultReconcilesRecordingFailure(t, false)
}

func testResultReconcilesRecordingFailure(t *testing.T, workflow bool) {
	f := newTrustWorkspace(t, true)
	// Gate input is captured while sound. The gate callback creates the failure
	// after engine post-observation, immediately before completion readiness.
	f.lease.Workflow.ProcessYAML += "gate_bindings:\n - transition: {from: working, to: delivered}\n   gate: verification\ngates:\n verification: {}\n"
	h, c, clock := resultAuthority(t, f)
	var fail atomic.Bool
	recorded, failed := make(chan struct{}, 16), make(chan error, 1)
	provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{Before: func(call workspacerecordfake.Call) context.Context {
			if fail.CompareAndSwap(true, false) {
				expired, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
				cancel()
				return expired
			}
			return nil
		}, After: func(_ workspacerecordfake.Call, err error) {
			if err != nil {
				failed <- err
				return
			}
			select {
			case recorded <- struct{}{}:
			default:
			}
		}}
	})
	scoped, workspace := scopeRunWorkspace(provider, h)
	defer func() { _ = workspace.closeObservation() }()
	var ws *executor.Workspace
	engine := &trustEngine{run: func(w *executor.Workspace) {
		ws = w
		waitIsolationSignal(t, recorded, "initial record not completed")
	}}
	gates := resultReconcileGates{run: func() {
		fail.Store(true)
		clock.advance(time.Second)
		if err := c.renew(false, false); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-failed:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("record error=%v", err)
			}
		case <-t.Context().Done():
			t.Fatal("record failure not published")
		}
		if !executor.WorktreeRecordActivityStale(ws.RootDir) {
			t.Fatal("failure did not publish stale marker")
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), "activity-stale.json")); err != nil {
			t.Fatal(err)
		}
		if err := h.Check(); err != nil {
			t.Fatalf("authority invalid after accepted renewal: %v", err)
		}
	}}
	backend := &trustBackend{}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	deps, bindErr := bindRunReporting(RunOnceConfig{Reporter: backend}, h, scoped, 1, "workspace_result")
	if bindErr != nil {
		t.Fatal(bindErr)
	}
	ctx := executor.WithRunEventSession(h.Context(), deps.session)
	var err error
	if workflow {
		runner := NewWorkflowRunner(deps.source, factory, deps.provisioner, gates)
		err = runner.RunWorkflow(ctx, f.lease)
	} else {
		runner := executor.NewRunnerRuntime(*f.lease, deps.provisioner, engine, gates, deps.source)
		runner.SetTerminalAdmission(h)
		err = runner.Run(ctx)
	}
	if authorityErr := h.LossError(); authorityErr != nil {
		t.Fatalf("authority invalid at completion: %v", authorityErr)
	}
	if err != nil {
		var recovery *executor.ExternalEffectRecoveryError
		if !errors.As(err, &recovery) {
			t.Fatalf("unexpected completion error: %v", err)
		}
		if engine.calls != 1 || len(backend.results) != 0 || len(backend.reasons) != 0 {
			t.Fatal("recovery issued a fallback or repeated engine execution")
		}
		t.Logf("accepted epoch=%d; authority valid; engine completed; marker published; completion recovery cause=%v; complete=0 fail=0", c.epoch, recovery.Err)
		t.Errorf("expected successful completion after one transient recording failure, got recovery: %v", recovery.Err)
	} else if len(backend.results) != 1 || backend.results[0].WorkspaceResultRef == nil || len(backend.reasons) != 0 {
		t.Fatal("successful completion did not name exactly one retained result")
	}
}
