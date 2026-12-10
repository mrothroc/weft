package executor

import "context"

// Only the host's taskless ad hoc authority has a discard path for this failure.
func (f *RunFinalizer) canSettleDirtyResult(ctx context.Context, cause error) bool {
	dirty, ok := cause.(*WorkspaceResultRecoveryError)
	if !ok || dirty == nil || dirty.Err != errWorkspaceResultUncommitted || f.config.Admission == nil {
		return false
	}
	binding, ok := LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(f.owner.Binding()) || binding.Run.Placement != "adhoc" || binding.TaskID != "" ||
		binding.Run.Validate() != nil || binding.Run.Lease != binding.Lease || f.Check(ctx, nil) != nil {
		return false
	}
	f.mu.Lock()
	ws, prepared := f.workspace, f.preparation != nil
	f.mu.Unlock()
	if prepared || ws == nil || ws.ManagedIdentity == nil || dirty.RootDir != ws.RootDir ||
		ws.ManagedIdentity.RunID != binding.Run.RunID || ws.ManagedIdentity.Lease != binding.Lease {
		return false
	}
	drain := f.processDrain.Snapshot()
	if drain.State != "proven_drained" {
		return false
	}
	for _, proof := range drain.Evidence {
		if proof.Joined && proof.DrainKnown && !proof.NotStarted {
			return true
		}
	}
	return false
}
