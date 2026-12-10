package executor

import (
	"context"
	"path/filepath"
	"testing"
)

func TestV2CleanupIgnoresNewCallerRunLabel(t *testing.T) {
	p, repo, _ := managedWorktreeFixture(t)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "new-caller-label", TaskID: "fixture", RepoURL: repo, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	original := *record
	t.Cleanup(func() { _ = writeWorktreeRecord(path, original); _ = p.Cleanup(context.Background(), ws) })
	record.Version = 2
	record.ExternalEffect = nil
	record.RunID = ""
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	if err := p.Cleanup(t.Context(), ws); err != nil {
		t.Fatalf("v2 cleanup imposed v3 run label: %v", err)
	}
}
