package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// resumeManagedProvisioner makes the worker's provisioner a
// LeaseWorkspaceProvisioner, so resume requires saved external-effect
// evidence. The embedded interface is nil: any provisioner call the resume
// path makes panics instead of passing silently.
type resumeManagedProvisioner struct {
	executor.LeaseWorkspaceProvisioner
}

func (p resumeManagedProvisioner) ScopeManagedLease(executor.LeaseRef, time.Duration, time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	return p, nil
}

func newManagedWorkerLoopForResume(t *testing.T, backend *resumeMockBackend, store *resumeMockCheckpointStore) *WorkerLoop {
	t.Helper()
	gateRunner := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner must not run for a checkpoint that cannot resume")
		return nil, nil
	}}
	wl := newWorkerLoopForResume(backend, gateRunner, store)
	wl.provisioner = resumeManagedProvisioner{}
	return wl
}

// A checkpoint whose workspace path is empty or relative names no location
// for its external-effect evidence. Under a managed provisioner it is
// corrupted: it is pruned and escalated as CHECKPOINT_CORRUPTED, and nothing
// is read relative to the worker's working directory.
func TestWorkerLoop_ResumeManagedUnusableWorkspacePathIsCorrupted(t *testing.T) {
	for name, path := range map[string]string{"empty": "", "relative": "workspace"} {
		t.Run(name, func(t *testing.T) {
			// A record in the process working directory must never be consulted.
			cwd := t.TempDir()
			if err := os.WriteFile(filepath.Join(cwd, "record.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(cwd)

			store := newResumeMockCheckpointStore()
			backend := &resumeMockBackend{}
			wl := newManagedWorkerLoopForResume(t, backend, store)
			cp := validCheckpoint(t)
			cp.WorkspacePath = path
			store.add(cp)

			if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
				t.Fatal(err)
			}
			if store.count() != 0 {
				t.Fatalf("corrupted checkpoint retained; escalations=%+v", backend.escalateCalls)
			}
			if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != "CHECKPOINT_CORRUPTED" {
				t.Fatalf("escalations = %+v, want one CHECKPOINT_CORRUPTED", backend.escalateCalls)
			}
		})
	}
}

// A checkpoint with a usable workspace path has its external effects checked
// before any prune: missing managed evidence holds the checkpoint as an
// external-effect recovery, even when the checkpoint is expired or lacks its
// gate set, so effect uncertainty is never erased by a delete.
func TestWorkerLoop_ResumeManagedEffectCheckPrecedesPrune(t *testing.T) {
	for name, corrupt := range map[string]func(*executor.GateCheckpoint){
		"expired":       func(cp *executor.GateCheckpoint) { cp.ExpiresAt = time.Now().Add(-time.Hour) },
		"zero_expiry":   func(cp *executor.GateCheckpoint) { cp.ExpiresAt = time.Time{} },
		"no_gate_names": func(cp *executor.GateCheckpoint) { cp.GateNames = nil },
		"missing_workspace": func(cp *executor.GateCheckpoint) {
			cp.WorkspacePath = filepath.Join(cp.WorkspacePath, "gone")
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := newResumeMockCheckpointStore()
			backend := &resumeMockBackend{}
			wl := newManagedWorkerLoopForResume(t, backend, store)
			cp := validCheckpoint(t)
			corrupt(&cp)
			store.add(cp)

			err := wl.processCheckpoint(context.Background(), &cp)
			var recovery *executor.ExternalEffectRecoveryError
			if !errors.As(err, &recovery) {
				t.Fatalf("processCheckpoint error = %v, want ExternalEffectRecoveryError", err)
			}
			if len(backend.escalateCalls) != 0 {
				t.Fatalf("checkpoint pruned before its external effects were checked: %+v", backend.escalateCalls)
			}
		})
	}
}
