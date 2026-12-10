package executor

// PreserveWorkspaceResultReconciler forwards physical readiness while preserving
// every existing optional provisioner capability, including their absence.
func PreserveWorkspaceResultReconciler(base Provisioner, reconciler WorkspaceResultReconciler) Provisioner {
	if reconciler == nil {
		return base
	}
	if managed, ok := base.(LeaseWorkspaceProvisioner); ok {
		return struct {
			LeaseWorkspaceProvisioner
			WorkspaceResultReconciler
		}{managed, reconciler}
	}
	disposition, d := base.(WorkspaceDispositionRecorder)
	verifier, v := base.(TeardownVerifier)
	renewal, n := base.(WorkspaceRenewalRecorder)
	switch {
	case d && v && n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			WorkspaceDispositionRecorder
			TeardownVerifier
			WorkspaceRenewalRecorder
		}{base, reconciler, disposition, verifier, renewal}
	case !d && v && n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			TeardownVerifier
			WorkspaceRenewalRecorder
		}{base, reconciler, verifier, renewal}
	case d && !v && n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			WorkspaceDispositionRecorder
			WorkspaceRenewalRecorder
		}{base, reconciler, disposition, renewal}
	case d && v && !n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			WorkspaceDispositionRecorder
			TeardownVerifier
		}{base, reconciler, disposition, verifier}
	case !d && !v && n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			WorkspaceRenewalRecorder
		}{base, reconciler, renewal}
	case !d && v && !n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			TeardownVerifier
		}{base, reconciler, verifier}
	case d && !v && !n:
		return struct {
			Provisioner
			WorkspaceResultReconciler
			WorkspaceDispositionRecorder
		}{base, reconciler, disposition}
	default:
		return struct {
			Provisioner
			WorkspaceResultReconciler
		}{base, reconciler}
	}
}
