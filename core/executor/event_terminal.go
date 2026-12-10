package executor

import (
	"context"
	"errors"
)

type preparedRunEventKey struct{}
type preparedRunEvent struct {
	payload TerminalPayload
	workspaceResultEvidence
}

func withPreparedRunEvent(ctx context.Context, payload TerminalPayload, evidence workspaceResultEvidence) context.Context {
	payload.ProcessDrain = CloneDrainEvidence(payload.ProcessDrain)
	capability := &preparedRunEvent{payload: payload, workspaceResultEvidence: evidence}
	return context.WithValue(ctx, preparedRunEventKey{}, capability)
}
func preparedRunEventFromContext(ctx context.Context) *preparedRunEvent {
	p, _ := ctx.Value(preparedRunEventKey{}).(*preparedRunEvent)
	return p
}
func validatePreparedRunEvent(ctx context.Context, payload TerminalPayload) error {
	prepared := preparedRunEventFromContext(ctx)
	if prepared == nil {
		return errors.New("terminal event lacks frozen finalizer capability")
	}
	a, err := canonicalRunJSON(prepared.payload)
	if err != nil {
		return err
	}
	b, err := canonicalRunJSON(payload)
	if err != nil {
		return err
	}
	if string(a) != string(b) || !SameDrainEvidence(prepared.payload.ProcessDrain, payload.ProcessDrain) {
		return errors.New("terminal event differs from frozen selection")
	}
	return nil
}
func terminalResultReference(ref *WorkspaceResultRef) map[string]any {
	if ref == nil {
		return nil
	}
	return map[string]any{"kind": "git_branch", "repository_locator": ref.RepositoryCommonDir, "ref_name": ref.Branch, "head_commit": ref.HeadCommit, "base_commit": ref.BaseCommit}
}

// SnapshotResultReference is the public, non-success projection of a saved tree.
func SnapshotResultReference(ref WorkspaceResultRef) map[string]any {
	out := terminalResultReference(&ref)
	out["result_kind"] = UncommittedSnapshotReason
	return out
}
