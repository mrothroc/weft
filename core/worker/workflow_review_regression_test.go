//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestWorkflowReviewManagedNoWorkReadiness(t *testing.T) {
	f := newTrustWorkspace(t, true)
	f.lease.Workflow.ProcessYAML = `process: {name: no-work}
initial: delivered
states:
 - {name: delivered, terminal: true, terminal_kind: success}
`
	p := &trustInvalidProvisioner{LeaseWorkspaceProvisioner: f.provider}
	t.Cleanup(func() {
		if p.root != "" {
			if err := os.WriteFile(filepath.Join(p.root, ".git"), p.marker, 0600); err != nil {
				t.Error(err)
			}
			_ = f.provider.Cleanup(context.Background(), &executor.Workspace{ID: filepath.Base(filepath.Dir(p.root)), RootDir: p.root, RepoURL: f.repo})
		}
	})
	b := &trustBackend{}
	e := &trustEngine{}
	factory := func(string) (executor.RuntimeEngine, error) { return e, nil }
	err := NewWorkflowRunner(b, factory, p, approvingGates()).RunWorkflow(context.Background(), f.lease)
	var failure *executor.WorkspaceProvisionError
	if !errors.As(err, &failure) || failure.Reason() != "WORKSPACE_FAILURE" {
		t.Fatalf("zero-work managed admission did not return typed WORKSPACE_FAILURE: %v", err)
	}
	if e.calls != 0 || len(b.results) != 0 || len(b.states) != 0 {
		t.Fatalf("invalid no-work workspace advanced: engine=%d complete=%v states=%v", e.calls, b.results, b.states)
	}
}

func TestWorkflowReviewMissingResultIdentity(t *testing.T) {
	t.Run("managed", func(t *testing.T) {
		f := newTrustWorkspace(t, true)
		b := &trustBackend{}
		fault := newManagedIdentityFault(f.provider)
		var ws *executor.Workspace
		e := &trustEngine{run: func(w *executor.Workspace) { ws = w; fault.HideIdentity(w) }}
		t.Cleanup(func() {
			if ws != nil {
				_ = f.provider.Cleanup(context.Background(), ws)
			}
		})
		err := trustRun(t, f, b, e, fault, approvingGates())
		var recovery *executor.WorkspaceResultRecoveryError
		if !errors.As(err, &recovery) {
			t.Errorf("managed result without identity was not refused with WorkspaceResultRecoveryError: %v", err)
		}
		if len(b.results) != 0 || len(b.reasons) != 0 || trustHasState(b.states, "delivered") {
			t.Errorf("unnamed managed result completed or fallback reported: complete=%v fail=%v states=%v", b.results, b.reasons, b.states)
		}
		if ws == nil {
			t.Fatal("engine never acquired workspace")
		}
		if _, err := os.Stat(ws.RootDir); err != nil {
			t.Errorf("unnamed managed result lost recovery workspace: %v", err)
		}
	})
	t.Run("nonmanaged", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		b := &trustBackend{}
		p := guardTestProvisioner{ws: &executor.Workspace{RootDir: t.TempDir()}}
		e := &trustEngine{}
		factory := func(string) (executor.RuntimeEngine, error) { return e, nil }
		lease := &executor.TaskLease{TaskID: "nonmanaged", LeaseToken: "nonmanaged-token", RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: trustWorkflow}}
		if err := NewWorkflowRunner(b, factory, p, approvingGates()).RunWorkflow(context.Background(), lease); err != nil {
			t.Fatal(err)
		}
		if e.calls != 1 || len(b.results) != 1 || b.results[0].WorkspaceResultRef != nil {
			t.Fatalf("nonmanaged contract changed: engine=%d results=%v", e.calls, b.results)
		}
	})
}
