package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inspectionOnlyRecord provisions one managed worktree and retains it for
// inspection, returning the discovered record.
func inspectionOnlyRecord(t *testing.T) (WorktreeRecord, string) {
	t.Helper()
	p, source, base := managedWorktreeFixture(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "discard-run", TaskID: "discard", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(ctx, ws, WorktreeInspectionOnly); err != nil {
		t.Fatal(err)
	}
	entries, err := DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 1 || entries[0].Err != nil {
		t.Fatalf("discovery=%+v,%v", entries, err)
	}
	return *entries[0].Record, source
}

func TestInspectManagedWorktreeDiscardGitRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name string
		want string
	}{
		{"locked", "git worktree is locked"},
		{"locked-symlinked-root", "git worktree is locked"},
		{"unregistered", "not registered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, source := inspectionOnlyRecord(t)
			if _, err := InspectManagedWorktreeDiscard(context.Background(), record); err != nil {
				t.Fatalf("eligible record refused before the fault: %v", err)
			}
			switch tc.name {
			case "locked":
				worktreeCharacterizationGit(t, source, "worktree", "lock", "--", record.RootDir)
			case "locked-symlinked-root":
				worktreeCharacterizationGit(t, source, "worktree", "lock", "--", record.RootDir)
				alias := filepath.Join(t.TempDir(), "slot-alias")
				if err := os.Symlink(filepath.Dir(record.RootDir), alias); err != nil {
					t.Fatal(err)
				}
				record.RootDir = filepath.Join(alias, filepath.Base(record.RootDir))
			case "unregistered":
				gitFile, err := os.ReadFile(filepath.Join(record.RootDir, ".git"))
				if err != nil {
					t.Fatal(err)
				}
				admin, ok := strings.CutPrefix(strings.TrimSpace(string(gitFile)), "gitdir: ")
				if !ok {
					t.Fatalf("unexpected worktree .git file %q", gitFile)
				}
				want := filepath.Join(record.CommonDir, "worktrees", filepath.Base(record.RootDir))
				if filepath.Clean(admin) != want {
					t.Fatalf("worktree admin dir = %q, want %q", admin, want)
				}
				if err := os.RemoveAll(want); err != nil {
					t.Fatal(err)
				}
			}
			_, err := InspectManagedWorktreeDiscard(context.Background(), record)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("discard preflight error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestInspectManagedWorktreeSettledDiscardEligibility(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, source, base := managedWorktreeFixture(t)
	ctx := t.Context()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "settled-run", TaskID: "settled", RepoURL: source, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := DiscoverManagedWorktrees(ctx, base, source)
	if err != nil || len(entries) != 1 || entries[0].Err != nil || entries[0].Record == nil {
		t.Fatalf("discovery=%+v, %v", entries, err)
	}
	record := *entries[0].Record
	if record.State != worktreeRecordReady || record.RecoveryDisposition != WorktreeRecoveryUnsettled {
		t.Fatalf("fixture record is %s/%s, want ready/recovery-unsettled", record.State, record.RecoveryDisposition)
	}
	t.Run("recovery-unsettled", func(t *testing.T) {
		ref, err := InspectManagedWorktreeSettledDiscard(t.Context(), record)
		if err != nil || ref == nil || ref.Branch != "refs/heads/"+record.Branch || ref.BaseCommit != record.BaseCommit {
			t.Fatalf("settled discard inspection returned %v, %v for %s", ref, err, ws.ID)
		}
	})
	for _, disposition := range []string{WorktreeInspectionOnly, WorktreeCleanupReady, WorktreeUnpublished, ""} {
		t.Run("refuses-"+disposition, func(t *testing.T) {
			changed := record
			changed.RecoveryDisposition = disposition
			if ref, err := InspectManagedWorktreeSettledDiscard(t.Context(), changed); err == nil || ref != nil {
				t.Fatalf("settled entry accepted %q: %v, %v", disposition, ref, err)
			}
		})
	}
}
