package executor

import (
	"context"
	"errors"
	"log/slog"
)

// WorkspaceResultReconciler joins acquisition-local activity evidence before
// successful result inspection. It neither renews authority nor waives checks.
type WorkspaceResultReconciler interface {
	ReconcileWorkspaceResult(context.Context, *Workspace, LeaseRef) error
}

type workspaceActivityReconcilerKey struct{}
type workspaceActivityRequestKey struct{}

type workspaceActivityReconciler struct{ WorkspaceResultReconciler }

// WithWorkspaceActivityReconciliation binds the fresh acquisition's recorder
// for live readiness and gate reads. A nil reconciler shadows an outer run.
func WithWorkspaceActivityReconciliation(ctx context.Context, reconciler WorkspaceResultReconciler) context.Context {
	return context.WithValue(ctx, workspaceActivityReconcilerKey{}, workspaceActivityReconciler{reconciler})
}

// WorkspaceActivityReconciliationRequested identifies a live read that must
// leave recording open after reconciliation.
func WorkspaceActivityReconciliationRequested(ctx context.Context) bool {
	requested, _ := ctx.Value(workspaceActivityRequestKey{}).(bool)
	return requested
}

func reconcileStaleWorkspaceActivity(ctx context.Context, ws *Workspace, ref LeaseRef, err, stale error) bool {
	if !errors.Is(err, stale) || ctx.Err() != nil {
		return false
	}
	binding, _ := ctx.Value(workspaceActivityReconcilerKey{}).(workspaceActivityReconciler)
	return binding.WorkspaceResultReconciler != nil &&
		binding.ReconcileWorkspaceResult(context.WithValue(ctx, workspaceActivityRequestKey{}, true), ws, ref) == nil
}

func logWorkspaceActivityReconciled(ctx context.Context, reader string, ws *Workspace) {
	slog.InfoContext(ctx, "transient workspace recording failure reconciled", "reader", reader, "workspace", ws.RootDir)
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
