//go:build unix

package worker

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestTmpdirCheckpointCannotCompleteWithoutBaseline(t *testing.T) {
	for _, providerChanged := range []bool{false, true} {
		name := "same_provisioner"
		if providerChanged {
			name = "provisioner_changed"
		}
		t.Run(name, func(t *testing.T) {
			isolateTmpdirCompletionTest(t)
			cp := validCheckpoint(t)
			cp.GateNames = []string{"verification"}
			cp.PassedGates = []gate.GateResult{{GateName: "verification", Passed: true}}
			store := newResumeMockCheckpointStore()
			ref := executor.LeaseRef{Token: cp.LeaseToken, Generation: cp.LeaseGeneration}
			run := fixtureRun(ref.Token, ref.Generation)
			store.runs[ref] = run
			provider := executor.NewTmpdirProvisioner()
			ws, err := provider.Provision(t.Context(), executor.ProvisionOpts{TaskID: cp.TaskID, Lease: ref, RunID: run.RunID})
			if err != nil {
				t.Fatal(err)
			}
			writeTmpdirChange(t, ws.RootDir, "saved-work")
			cp.WorkspacePath = ws.RootDir
			store.add(cp)

			backend := &resumeMockBackend{}
			loop := newWorkerLoopForResume(backend, approvingGates(), store)
			loop.provisioner = executor.NewTmpdirProvisioner()
			if providerChanged {
				loop.provisioner = guardTestProvisioner{ws: &executor.Workspace{RootDir: t.TempDir()}}
			}
			err = loop.processCheckpoint(t.Context(), &cp)
			var recovery *executor.WorkspaceResultRecoveryError
			if !errors.As(err, &recovery) || recovery.RootDir != cp.WorkspacePath {
				t.Errorf("want tmpdir workspace recovery after restart, got %v", err)
			}
			if len(backend.completeCalls)+len(backend.failCalls)+len(backend.escalateCalls) != 0 {
				t.Errorf("resume submitted a terminal report: complete=%d fail=%d escalate=%d", len(backend.completeCalls), len(backend.failCalls), len(backend.escalateCalls))
			}
			if store.count() != 1 || store.deleteCount != 0 {
				t.Errorf("resume discarded recovery checkpoint: count=%d deletions=%d", store.count(), store.deleteCount)
			}
			if data, err := os.ReadFile(filepath.Join(cp.WorkspacePath, "saved-work")); err != nil || string(data) != "changed\n" {
				t.Errorf("resume lost workspace material: content=%q err=%v", data, err)
			}
		})
	}
}
