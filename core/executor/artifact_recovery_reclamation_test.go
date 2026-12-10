package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestArtifactRecoveryExplicitReclamationKeepsSiblingAndBranch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var workspaces []*Workspace
	for _, name := range []string{"recover", "sibling"} {
		ws, err := p.Provision(ctx, ProvisionOpts{RunID: "artifact-" + name, TaskID: name, RepoURL: source, Lease: managedTestLease().Ref})
		if err != nil {
			t.Fatal(err)
		}
		workspaces = append(workspaces, ws)
		if err := os.MkdirAll(filepath.Join(ws.RootDir, ".weft", "artifacts"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws.RootDir, ".weft", "artifacts", "output.md"), []byte(name+" output"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(ctx, ws, WorktreeRecoveryUnsettled); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 2 {
		t.Fatalf("discover retained workspaces: entries=%+v err=%v", entries, err)
	}
	var target *WorktreeRecord
	for _, entry := range entries {
		if entry.Err != nil || entry.Record == nil {
			t.Fatalf("invalid retained workspace: %+v", entry)
		}
		if entry.Record.RootDir == workspaces[0].RootDir {
			copy := *entry.Record
			target = &copy
		}
	}
	if target == nil {
		t.Fatal("discovery omitted recovery target")
	}
	// The operator verifies a separate local copy before authorizing removal.
	output := filepath.Join(workspaces[0].RootDir, ".weft", "artifacts", "output.md")
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	recovered := filepath.Join(t.TempDir(), "recovered.md")
	if err := os.WriteFile(recovered, data, 0600); err != nil { //nolint:gosec // G703: destination is a fixed filename in this test's private t.TempDir.
		t.Fatal(err)
	}
	if err := FinalizeManagedWorktree(ctx, base, *target); err == nil {
		t.Fatal("reclamation finalized metadata before exact tree removal")
	}
	if err := RemoveManagedWorktreeTree(ctx, base, *target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(workspaces[0].RootDir), "record.json")); err != nil {
		t.Errorf("tree removal discarded record before finalization: %v", err)
	}
	if err := FinalizeManagedWorktree(ctx, base, *target); err != nil {
		t.Fatal(err)
	}
	if err := FinalizeManagedWorktree(ctx, base, *target); err != nil {
		t.Fatalf("exact metadata finalization retry failed: %v", err)
	}
	if _, err := os.Stat(workspaces[0].RootDir); !os.IsNotExist(err) {
		t.Errorf("explicit reclamation left target tree: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(workspaces[1].RootDir, ".weft", "artifacts", "output.md")); err != nil || string(got) != "sibling output" {
		t.Errorf("reclamation damaged sibling: got=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(recovered); err != nil || string(got) != "recover output" {
		t.Errorf("reclamation damaged recovered copy: got=%q err=%v", got, err)
	}
	if got := worktreeCharacterizationGit(t, source, "rev-parse", "refs/heads/"+target.Branch); got != target.BaseCommit {
		t.Errorf("explicit reclamation lost retained branch: got=%s want=%s", got, target.BaseCommit)
	}
}

func TestArtifactRecoveryReclamationRejectsChangedRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "artifact-recovery", TaskID: "recover", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(ctx, ws, managedTestLease().Ref, time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveManagedWorktreeTree(ctx, base, *record); err == nil {
		t.Fatal("reclamation accepted a record changed after operator inspection")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Errorf("stale reclamation removed the tree: %v", err)
	}
}

func TestArtifactRecoveryReclamationHonoursExpiredContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "artifact-bounded", TaskID: "recover", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if err := RemoveManagedWorktreeTree(ctx, base, *record); err == nil {
		t.Fatal("reclamation ignored its expired bound")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Errorf("expired reclamation removed the tree: %v", err)
	}
}
