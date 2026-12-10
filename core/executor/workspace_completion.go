package executor

import "context"

// CaptureCompletionWorkspaceResult validates delivery before success is prepared.
func CaptureCompletionWorkspaceResult(ctx context.Context, ws *Workspace, lease LeaseRef, result *RunResult) error {
	if ws.IsBuiltinTmpdirAllocation() {
		return captureTmpdirCompletion(ctx, ws, lease, result)
	}
	ref, err := CaptureWorkspaceResult(ctx, ws, lease)
	if err == nil {
		result.WorkspaceResultRef = ref
	}
	return err
}
