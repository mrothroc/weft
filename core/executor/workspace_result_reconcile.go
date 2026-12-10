package executor

import "context"

// WorkspaceResultReconciler joins acquisition-local activity evidence before
// successful result inspection. It neither renews authority nor waives checks.
type WorkspaceResultReconciler interface {
	ReconcileWorkspaceResult(context.Context, *Workspace, LeaseRef) error
}

// ReconcileWorkspaceResult preserves legacy providers without an acquisition
// recorder. A failed managed readiness request retains typed result recovery.
func ReconcileWorkspaceResult(ctx context.Context, p Provisioner, ws *Workspace, ref LeaseRef) error {
	reconciler, ok := p.(WorkspaceResultReconciler)
	if !ok {
		return nil
	}
	if err := reconciler.ReconcileWorkspaceResult(ctx, ws, ref); err != nil {
		root := ""
		if ws != nil {
			root = ws.RootDir
		}
		return &WorkspaceResultRecoveryError{RootDir: root, Err: err}
	}
	return nil
}
