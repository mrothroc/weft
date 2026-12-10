package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func invocationWorkspaceFixture(t *testing.T) (*Workspace, TaskLease) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	_, repo, tmp := worktreeCharacterizationRepo(t)
	lease := TaskLease{TaskID: "fixture", LeaseToken: "fixture-token", LeaseGeneration: "fixture-generation", Run: RunBinding{RunID: "fixture-run"}, Contract: TaskContract{RepoURL: repo, WorkspaceMode: string(ModeWorktree)}}
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: filepath.Join(tmp, "invocation"), Lease: &ManagedWorktreeLease{Ref: LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, HeartbeatInterval: time.Hour, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(t.Context(), ProvisionOptsFromLease(lease))
	if err != nil {
		t.Fatal(err)
	}
	return ws, lease
}

func TestManagedWorkspaceInvocationSnapshotAndAbsence(t *testing.T) {
	ws, lease := invocationWorkspaceFixture(t)
	root := ws.RootDir
	ctx := withManagedWorkspaceInvocation(t.Context(), ws, LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration})
	// The carrier must not retain either mutable caller-owned pointer.
	ws.RootDir = "changed"
	ws.ManagedIdentity.Branch = "changed"
	facts, err := ResolveManagedWorkspaceGit(ctx, root)
	if err != nil || facts == nil || facts.RootDir != root {
		t.Fatalf("snapshot lost: %+v, %v", facts, err)
	}
	// No Git reads are needed to shadow an inherited managed carrier.
	ctx = withManagedWorkspaceInvocation(ctx, &Workspace{RootDir: "missing"}, LeaseRef{})
	facts, err = ResolveManagedWorkspaceGit(ctx, "missing")
	if err != nil || facts != nil {
		t.Fatalf("unmanaged invocation inherited access: %+v, %v", facts, err)
	}
}

func TestManagedWorkspaceInvocationResolutionIsOptional(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{Type: "complete"}
		close(ch)
		return ch, nil
	})
	// A consumer that does not request Git facts must do no new validation/I/O.
	if _, err := engine.Execute(t.Context(), TaskLease{}, &Workspace{RootDir: "missing", ManagedIdentity: &ManagedWorkspaceIdentity{}}); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorkspaceInvocationDirtyRevision(t *testing.T) {
	ws, lease := invocationWorkspaceFixture(t)
	if err := os.WriteFile(filepath.Join(ws.RootDir, "revision"), []byte("unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := withManagedWorkspaceInvocation(t.Context(), ws, LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration})
	facts, err := ResolveManagedWorkspaceGit(ctx, ws.RootDir)
	if err != nil || facts == nil {
		t.Fatalf("dirty revision refused execution: %+v, %v", facts, err)
	}
	if _, err := CaptureWorkspaceResult(t.Context(), ws, ws.ManagedIdentity.Lease); err == nil || !strings.Contains(err.Error(), "uncommitted tracked or untracked changes") {
		t.Fatalf("dirty result accepted: %v", err)
	}
}

func TestManagedWorkspaceInvocationRefusesChangedIdentity(t *testing.T) {
	for _, change := range []string{"cwd", "lease", "branch", "backlink", "common"} {
		t.Run(change, func(t *testing.T) {
			ws, lease := invocationWorkspaceFixture(t)
			ref := LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			cwd := ws.RootDir
			switch change {
			case "cwd":
				cwd = ws.RepoURL
			case "lease":
				ref.Generation = "other"
			case "branch":
				worktreeCharacterizationGit(t, ws.RootDir, "checkout", "--detach")
			case "backlink":
				dir := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--absolute-git-dir")
				if err := os.WriteFile(filepath.Join(dir, "gitdir"), []byte(filepath.Join(ws.RepoURL, ".git")+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "common":
				ws.ManagedIdentity.RepositoryCommonDir = ws.RepoURL
			}
			ctx := withManagedWorkspaceInvocation(context.Background(), ws, ref)
			if facts, err := ResolveManagedWorkspaceGit(ctx, cwd); err == nil || facts != nil {
				t.Fatalf("changed %s accepted: %+v, %v", change, facts, err)
			}
		})
	}
}
