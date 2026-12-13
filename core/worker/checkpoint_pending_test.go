package worker

import (
	"context"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkflowCheckpointSaveMarksRecoveryPending(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	p := &dispositionGuardProvider{}
	runner := NewWorkflowRunner(&wfMockBackend{}, nil, p, nil)
	runner.workspaceRecovery = executor.NewWorkspaceRecoveryState(false)
	runner.workspaceRecovery.TerminalConfirmed()
	store := newCPMockCheckpointStore()
	runner.SetCheckpointStore(store)
	lease := terminalLease()
	ws := &executor.Workspace{RootDir: t.TempDir()}
	ctx := context.Background()
	runner.saveWorkflowCheckpoint(ctx, lease, ws, nil, gate.StageOutput{Data: "evidence"}, 0, &gateSequencePlan{bindings: []WorkflowGateBinding{{Gate: "verification"}}})
	if cp, err := store.LoadCheckpoint(ctx, lease.TaskID); err != nil || cp == nil {
		t.Fatalf("checkpoint missing: %v", err)
	}
	allowed, err := runner.workspaceRecovery.PrepareCleanup(ctx, p, ws)
	if err != nil || allowed || slices.Contains(p.values, executor.WorktreeCleanupReady) {
		t.Fatalf("checkpoint save permitted cleanup: allowed=%v err=%v dispositions=%v", allowed, err, p.values)
	}
}
