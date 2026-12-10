package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func resultFixture(t *testing.T) (Provisioner, *Workspace) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p, repo, _ := managedWorktreeFixture(t)
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "result-fixture", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Cleanup(context.Background(), ws) })
	return p, ws
}
func resultCapture(t *testing.T, ws *Workspace) *WorkspaceResultRef {
	t.Helper()
	ref, err := CaptureWorkspaceResult(context.Background(), ws, managedTestLease().Ref)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}
func TestWorkspaceResultCaptureAndCleanup(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := "unchanged"
		if changed {
			name = "changed"
		}
		t.Run(name, func(t *testing.T) {
			p, ws := resultFixture(t)
			base := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			if changed {
				managedCommit(t, ws.RootDir, "delivered")
			}
			ref := resultCapture(t, ws)
			if ref.BaseCommit != base || ref.Branch != "refs/heads/weft/lease/"+ws.ID || ref.HeadCommit != worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD") || ref.RepositoryCommonDir != ws.ManagedIdentity.RepositoryCommonDir {
				t.Fatalf("wrong delivery: %+v", ref)
			}
			if err := p.Cleanup(context.Background(), ws); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
				t.Fatalf("tree survived accepted cleanup: %v", err)
			}
			if err := ValidateWorkspaceResultRef(context.Background(), ref); err != nil {
				t.Fatalf("named result lost after cleanup: %v", err)
			}
			if changed && worktreeCharacterizationGit(t, ref.RepositoryCommonDir, "show", ref.HeadCommit+":delivered") != "delivered" {
				t.Fatal("retained commit has wrong content")
			}
		})
	}
}
func TestWorkspaceResultCaptureRefusals(t *testing.T) {
	for _, fault := range []string{"tracked_dirty", "untracked_dirty", "detached", "switched", "moved_ref", "missing_branch", "unreadable_head", "unreadable_base", "ancestry", "missing_record", "record_mismatch", "wrong_common", "wrong_root", "lease_mismatch", "quarantine"} {
		t.Run(fault, func(t *testing.T) {
			_, ws := resultFixture(t)
			managedCommit(t, ws.RootDir, "delivered")
			id := ws.ManagedIdentity
			recordPath := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			recordBytes, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				// #nosec G703 -- Restore only the record in this test-owned managed allocation.
				_ = os.WriteFile(recordPath, recordBytes, 0600)
			})
			lease := managedTestLease().Ref
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch fault {
			case "tracked_dirty":
				write(filepath.Join(ws.RootDir, "delivered"), "dirty")
			case "untracked_dirty":
				write(filepath.Join(ws.RootDir, "untracked"), "dirty")
			case "detached":
				worktreeCharacterizationGit(t, ws.RootDir, "checkout", "--detach")
			case "switched":
				worktreeCharacterizationGit(t, ws.RootDir, "checkout", "-b", "another")
			case "moved_ref":
				worktreeCharacterizationGit(t, ws.RootDir, "update-ref", id.Branch, id.BaseCommit)
			case "missing_branch":
				worktreeCharacterizationGit(t, ws.RootDir, "update-ref", "-d", id.Branch)
			case "unreadable_head":
				head := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
				write(filepath.Join(id.RepositoryCommonDir, filepath.FromSlash(id.Branch)), strings.Repeat("1", len(head))+"\n")
				t.Cleanup(func() { worktreeCharacterizationGit(t, id.RepositoryCommonDir, "update-ref", id.Branch, head) })
			case "unreadable_base":
				object := filepath.Join(id.RepositoryCommonDir, "objects", id.BaseCommit[:2], id.BaseCommit[2:])
				if err := os.Rename(object, object+".hidden"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Rename(object+".hidden", object); err != nil {
						t.Error(err)
					}
				})
			case "ancestry":
				tree := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD^{tree}")
				unrelated := worktreeCharacterizationGit(t, ws.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit-tree", tree, "-m", "unrelated")
				worktreeCharacterizationGit(t, ws.RootDir, "reset", "--hard", unrelated)
			case "missing_record":
				if err := os.Remove(recordPath); err != nil {
					t.Fatal(err)
				}
			case "record_mismatch":
				record, err := readWorktreeRecord(recordPath)
				if err != nil {
					t.Fatal(err)
				}
				record.LeaseGeneration = "other"
				if err := writeWorktreeRecord(recordPath, *record); err != nil {
					t.Fatal(err)
				}
			case "wrong_common":
				copy := *id
				copy.RepositoryCommonDir = t.TempDir()
				ws.ManagedIdentity = &copy
			case "wrong_root":
				copy := *id
				copy.RootDir = ws.RepoURL
				ws.ManagedIdentity = &copy
			case "lease_mismatch":
				lease.Generation = "other"
			case "quarantine":
				write(filepath.Join(filepath.Dir(ws.RootDir), worktreeQuarantineFileName), "{}")
			}
			_, err = CaptureWorkspaceResult(context.Background(), ws, lease)
			var recovery *WorkspaceResultRecoveryError
			if !errors.As(err, &recovery) || recovery.RootDir != ws.RootDir {
				t.Fatalf("%s should retain typed recovery: %v", fault, err)
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatalf("recovery destroyed root: %v", err)
			}
		})
	}
}
func TestWorkspaceResultMovedAfterCaptureRetainsTree(t *testing.T) {
	p, ws := resultFixture(t)
	managedCommit(t, ws.RootDir, "delivered")
	ref := resultCapture(t, ws)
	worktreeCharacterizationGit(t, ws.RootDir, "update-ref", ref.Branch, ref.BaseCommit)
	var recovery *WorkspaceResultRecoveryError
	if err := p.Cleanup(context.Background(), ws); !errors.As(err, &recovery) {
		t.Fatalf("changed ref cleanup did not fail closed: %v", err)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatalf("changed ref lost tree: %v", err)
	}
	worktreeCharacterizationGit(t, ws.RootDir, "update-ref", ref.Branch, ref.HeadCommit)
}
func TestWorkspaceResultIgnoredAndNonmanaged(t *testing.T) {
	_, ws := resultFixture(t)
	if err := os.WriteFile(filepath.Join(ws.RootDir, ".gitignore"), []byte("cache\n"), 0600); err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, ws.RootDir, "add", ".gitignore")
	worktreeCharacterizationGit(t, ws.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "ignore cache")
	if err := os.WriteFile(filepath.Join(ws.RootDir, "cache"), []byte("ignored"), 0600); err != nil {
		t.Fatal(err)
	}
	resultCapture(t, ws)
	if ref, err := CaptureWorkspaceResult(context.Background(), &Workspace{RootDir: t.TempDir()}, LeaseRef{}); err != nil || ref != nil {
		t.Fatalf("nonmanaged contract changed: ref=%v err=%v", ref, err)
	}
}

func TestWorkspaceResultCanceledCaptureRetains(t *testing.T) {
	_, ws := resultFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := CaptureWorkspaceResult(ctx, ws, managedTestLease().Ref)
	var recovery *WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || !errors.Is(err, context.Canceled) {
		t.Fatalf("capture lost recovery classification or cancellation cause: %v", err)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatalf("canceled capture destroyed root: %v", err)
	}
}
