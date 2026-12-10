//go:build !unix

package adhoclease

import (
	"context"
	"errors"
	"os"

	"wefthq.dev/weft/core/executor"
)

var errDiscardEvidenceUnsupported = errors.New("workspace evidence capture requires native process locks")

func (*Store) captureDiscardEvidence(_ context.Context, _ string, record executor.WorktreeRecord, _ executor.WorkspaceResultRef) (*discardEvidence, error) {
	return nil, &WorkspaceEvidenceIncomplete{Root: record.RootDir, Err: errDiscardEvidenceUnsupported}
}

func (*Store) openDiscardEvidence(string, string) (*os.File, error) {
	return nil, errDiscardEvidenceUnsupported
}
