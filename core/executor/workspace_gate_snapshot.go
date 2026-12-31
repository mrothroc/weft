package executor

import (
	"context"
	"errors"
)

// WorkspaceGateSnapshot records neutral workspace facts immediately before gates.
// Unlike terminal delivery it can describe a dirty tree and is never cached for cleanup.
type WorkspaceGateSnapshot struct {
	// CheckoutCommonDir pins a private checkout. ResultRef always names the retained branch.
	CheckoutCommonDir string             `json:"checkout_common_dir,omitempty"`
	Managed           bool               `json:"managed"`
	ResultRef         WorkspaceResultRef `json:"result_ref"`
	Dirty             bool               `json:"dirty"`
}

// CaptureWorkspaceGateSnapshot cannot downgrade a known managed acquisition when
// its identity is missing. The caller captures acquisition mode before wrappers.
func CaptureWorkspaceGateSnapshot(ctx context.Context, ws *Workspace, lease LeaseRef, managed bool) (*WorkspaceGateSnapshot, error) {
	if !managed {
		return nil, nil
	}
	root := ""
	if ws != nil {
		root = ws.RootDir
	}
	if ws == nil || ws.ManagedIdentity == nil {
		return nil, &WorkspaceResultRecoveryError{RootDir: root, Err: errors.New("managed workspace gate identity is missing")}
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	evidence, err := captureWorkspaceResultEvidence(ctx, ws, lease, resultForGate)
	if reconcileStaleWorkspaceActivity(ctx, ws, lease, err, errManagedResultActivityStale) {
		evidence, err = captureWorkspaceResultEvidence(ctx, ws, lease, resultForGate)
		if err == nil {
			logWorkspaceActivityReconciled(ctx, "gate_snapshot", ws)
		}
	}
	if err != nil {
		return nil, err
	}
	snapshot := &WorkspaceGateSnapshot{Managed: true, ResultRef: *evidence.candidate, Dirty: evidence.candidateDirty}
	if ws.ManagedIdentity.privateStore {
		snapshot.CheckoutCommonDir = ws.ManagedIdentity.executionDir()
	}
	return snapshot, nil
}
