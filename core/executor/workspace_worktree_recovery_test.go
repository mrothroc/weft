package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedWorktreeRecoverySplit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "split", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 1 || entries[0].Err != nil {
		t.Fatalf("discovery=%+v,%v", entries, err)
	}
	record := *entries[0].Record
	if err := FinalizeManagedWorktree(ctx, base, record); err == nil {
		t.Fatal("finalized surviving tree")
	}
	if err := RemoveManagedWorktreeTree(ctx, base, record); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), "record.json")); err != nil {
		t.Fatalf("transaction failure lost addressable record: %v", err)
	}
	// Simulate a failed commit after Git removal: restart discovery and exact
	// removal retry leave the record until metadata finalization is authorized.
	entries, err = DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 1 {
		t.Fatalf("missing-tree restart=%+v,%v", entries, err)
	}
	if err := RemoveManagedWorktreeTree(ctx, base, *entries[0].Record); err != nil {
		t.Fatal(err)
	}
	if err := FinalizeManagedWorktree(ctx, base, record); err != nil {
		t.Fatal(err)
	}
	if err := FinalizeManagedWorktree(ctx, base, record); err != nil {
		t.Fatalf("finalization retry=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(ws.RootDir)); !os.IsNotExist(err) {
		t.Fatalf("slot remains: %v", err)
	}
}
func TestManagedWorktreeRecoveryChangedRecordRetained(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "changed", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Cleanup(ctx, ws) }()
	entries, err := DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 1 {
		t.Fatalf("discovery=%+v,%v", entries, err)
	}
	if err := p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(ctx, ws, managedTestLease().Ref, time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveManagedWorktreeTree(ctx, base, *entries[0].Record); err == nil {
		t.Fatal("removed after record changed")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal(err)
	}
}
func TestManagedWorktreeDiscoveryQuarantinesCorruption(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "corrupt", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 1 || entries[0].Err == nil {
		t.Fatalf("corrupt discovery=%+v,%v", entries, err)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), "quarantine.json")); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorktreePublishFailureRemainsUnpublished(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provider, repo, base := managedWorktreeFixture(t)
	p := provider.(*managedWorktreeProvisioner)
	failure := errors.New("publish transition rejected")
	writes := 0
	p.writeRecord = func(path string, r WorktreeRecord) error {
		writes++
		if writes == 1 && (r.State != worktreeRecordAllocating || r.RecoveryDisposition != WorktreeUnpublished) {
			t.Fatalf("first record must certify unpublished allocation: %+v", r)
		}
		if r.State == worktreeRecordReady {
			return failure
		}
		return writeWorktreeRecord(path, r)
	}
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "publish-failure", RepoURL: repo})
	if !errors.Is(err, failure) || ws != nil {
		t.Fatalf("published failed allocation: ws=%+v err=%v", ws, err)
	}
	entries, err := DiscoverManagedWorktrees(t.Context(), base, repo)
	if err != nil || len(entries) != 1 || entries[0].Err != nil {
		t.Fatalf("discovery=%+v,%v", entries, err)
	}
	r := entries[0].Record
	if r.State != worktreeRecordAllocating || r.RecoveryDisposition != "unpublished" {
		t.Fatalf("allocation evidence=%+v", r)
	}
	if err := RemoveManagedWorktreeTree(t.Context(), base, *r); err != nil {
		t.Fatal(err)
	}
	if err := FinalizeManagedWorktree(t.Context(), base, *r); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorktreePublishedCannotBecomeUnpublished(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, _ := managedWorktreeFixture(t)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "published", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Cleanup(context.Background(), ws) })
	r, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil || r.RecoveryDisposition != WorktreeRecoveryUnsettled {
		t.Fatalf("published evidence=%+v,%v", r, err)
	}
	if err := p.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, "unpublished"); err == nil {
		t.Fatal("published allocation regressed to unpublished")
	}
	if err := NewWorkspaceRecoveryState(false).Hold(t.Context(), p, ws); err != nil {
		t.Fatal(err)
	}
	r, err = readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil || r.RecoveryDisposition != WorktreeRecoveryUnsettled {
		t.Fatalf("held evidence=%+v,%v", r, err)
	}
}

func TestManagedWorktreePartialPublishFailureRemainsUnpublished(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provider, repo, base := managedWorktreeFixture(t)
	p := provider.(*managedWorktreeProvisioner)
	worktreeCharacterizationGit(t, repo, "branch", "weft")
	failure := errors.New("partial publish rejected")
	p.writeRecord = func(path string, r WorktreeRecord) error {
		if r.RecoveryDisposition != WorktreeUnpublished {
			return failure
		}
		return writeWorktreeRecord(path, r)
	}
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "partial-publish", RepoURL: repo})
	if ws != nil || !errors.Is(err, failure) {
		t.Fatalf("partial publication=%+v,%v", ws, err)
	}
	entries, err := DiscoverManagedWorktrees(t.Context(), base, repo)
	if err != nil || len(entries) != 1 || entries[0].Err != nil || entries[0].Record.RecoveryDisposition != WorktreeUnpublished {
		t.Fatalf("allocation=%+v,%v", entries, err)
	}
	if err := RemoveManagedWorktreeTree(t.Context(), base, *entries[0].Record); err != nil {
		t.Fatal(err)
	}
	if err := FinalizeManagedWorktree(t.Context(), base, *entries[0].Record); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorktreeRenewalFailureMarksStale(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provider, repo, base := managedWorktreeFixture(t)
	p := provider.(*managedWorktreeProvisioner)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "stale", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	old, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	p.writeRecord = func(string, WorktreeRecord) error { return errors.New("record write failed") }
	if err := p.RecordWorkspaceRenewal(t.Context(), ws, managedTestLease().Ref, old.LastRenewalServerTime.Add(time.Second)); err == nil {
		t.Fatal("fault not applied")
	}
	record, err := readWorktreeRecord(path)
	if err != nil || !record.LastRenewalServerTime.Equal(old.LastRenewalServerTime) {
		t.Fatal("failed write moved anchor")
	}
	entries, err := DiscoverManagedWorktrees(t.Context(), base, repo)
	if err != nil || len(entries) != 1 || entries[0].Err == nil {
		t.Fatalf("stale record not retained: %+v,%v", entries, err)
	}
	p.writeRecord = nil
	if err := p.RecordWorkspaceRenewal(t.Context(), ws, managedTestLease().Ref, old.LastRenewalServerTime.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	entries, err = DiscoverManagedWorktrees(t.Context(), base, repo)
	if err != nil || len(entries) != 1 || entries[0].Err != nil {
		t.Fatalf("retry did not clear stale: %+v,%v", entries, err)
	}
	if err := p.Cleanup(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorktreeDiscoveryRepositoryBaseDiagnostic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, repo, _ := worktreeCharacterizationRepo(t)
	common, err := WorktreeCommonDirectory(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	worktreeCharacterizationGit(t, repo, "worktree", "add", "--detach", linked, "HEAD")
	t.Cleanup(func() { worktreeCharacterizationGit(t, repo, "worktree", "remove", "--force", linked) })
	cases := []struct{ name, source, base string }{
		{"source", repo, repo},
		{"source-child", repo, filepath.Join(repo, "managed")},
		{"common", linked, common},
		{"common-child", linked, filepath.Join(common, "managed")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := DiscoverManagedWorktrees(t.Context(), tc.base, tc.source)
			if err == nil || entries != nil {
				t.Fatalf("discovery admitted repository base: entries=%+v err=%v", entries, err)
			}
			if !strings.HasPrefix(err.Error(), "managed discovery base is inside repository:") {
				t.Fatalf("discovery diagnostic prefix lost: %v", err)
			}
			for _, path := range []string{tc.base, tc.source, common} {
				canonical, canonErr := CanonicalWorktreePath(path)
				if canonErr != nil {
					t.Fatal(canonErr)
				}
				if !strings.Contains(err.Error(), filepath.FromSlash(canonical)) {
					t.Fatalf("discovery diagnostic lacks path %q: %v", canonical, err)
				}
			}
		})
	}
}

func TestManagedWorktreeDiscoveryRefusesRelativeSource(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	entries, err := DiscoverManagedWorktrees(t.Context(), t.TempDir(), ".")
	if err == nil || err.Error() != "managed discovery requires absolute base and source" || entries != nil {
		t.Fatalf("relative source must be refused before canonicalization: entries=%+v err=%v", entries, err)
	}
}
