package adhoclease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
)

// WorkspaceEvidenceIncomplete means Git removal was never invoked for this
// attempt. The retained checkout can still be inspected at Root.
type WorkspaceEvidenceIncomplete struct {
	Root string
	Err  error
}

func (e *WorkspaceEvidenceIncomplete) Error() string {
	return fmt.Sprintf("workspace remains retained and inspectable in place at %q. Evidence barrier: %v. Inspect the retained tree and fix the capture error before retrying discard. If material is unsupported or oversized, preserve it separately before reducing the checkout", e.Root, e.Err)
}

func (e *WorkspaceEvidenceIncomplete) Unwrap() error { return e.Err }

func (s *Store) discardEvidenceLocation(id string, evidence *discardEvidence) *WorkspaceDiscardEvidenceLocation {
	if evidence == nil {
		return nil
	}
	return &WorkspaceDiscardEvidenceLocation{
		Path:   filepath.Join(s.layout.WorkspaceRecoveryEvidence(), id, evidence.SHA256+".zip"),
		SHA256: evidence.SHA256,
	}
}

func (s *Store) removeInspectionDiscardTree(ctx context.Context, base, id string, record executor.WorktreeRecord, ref *executor.WorkspaceResultRef, evidence *discardEvidence) error {
	if evidence == nil {
		return executor.RemoveManagedWorktreeTree(ctx, base, record, ref)
	}
	proof := executor.WorkspaceDiscardEvidence{
		OperationID: id,
		SHA256:      evidence.SHA256,
		Open: func() (io.ReadCloser, error) {
			return s.openDiscardEvidence(id, evidence.SHA256)
		},
	}
	err := executor.RemoveManagedWorktreeTreeWithEvidence(ctx, base, record, ref, proof)
	if errors.Is(err, executor.ErrWorkspaceDiscardEvidence) {
		return &WorkspaceEvidenceIncomplete{Root: record.RootDir, Err: err}
	}
	return err
}
