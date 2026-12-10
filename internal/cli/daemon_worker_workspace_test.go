package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workerlabels"
)

func TestPersistentWorkerNeedsNoLeaseRootVerifier(t *testing.T) {
	ctx := t.Context()
	attached, closeRegistry, err := attachWorkerLeaseRootRegistry(ctx, workerlabels.ShapePersistentProject)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRegistry()
	if attached != ctx || coreplugin.LeaseRootRegistrarFromContext(attached) != nil {
		t.Fatal("persistent worker acquired an unnecessary verifier")
	}
}

func TestManagedWorkerStartupRejectsRepositoryRuntime(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	workerInputEnvironment(&inputs, "WEFT_RUNTIME_DIR", "")
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree serialization requires unix")
	}
	for _, location := range []string{"checkout", "common-dir-only", "report-only", "outside"} {
		t.Run(location, func(t *testing.T) {
			workerInputEnvironment(&inputs, "HOME", t.TempDir())
			repo := filepath.Join(t.TempDir(), "repo")
			cliartifact.InitGitRepoForCLI(t, repo)
			cliWorkspaceGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
			source, home := repo, t.TempDir()
			switch location {
			case "checkout", "report-only":
				home = repo
			case "common-dir-only":
				home = filepath.Join(repo, ".git")
				source = filepath.Join(t.TempDir(), "linked")
				cliWorkspaceGit(t, repo, "worktree", "add", "--detach", source, "HEAD")
				t.Cleanup(func() { cliWorkspaceGit(t, repo, "worktree", "remove", "--force", source) })
			}
			workerInputEnvironment(&inputs, "HOME", home)
			base := runtimeLayoutForTest(t, home, inputs.Paths).Workspaces()
			reports := runtimeLayoutForTest(t, home, inputs.Paths).PruneReports()
			if location == "report-only" {
				if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), base); err != nil {
					t.Fatal(err)
				}
			}
			before := cliWorkspaceGit(t, source, "status", "--porcelain")
			provider, err := provisionerForShape(workerlabels.ShapePersistentProject, source, inputs)
			if location == "outside" {
				if err != nil || provider == nil {
					t.Fatalf("outside runtime refused: %v", err)
				}
			} else {
				if err == nil || provider != nil {
					t.Fatalf("startup admitted runtime inside %s: provider=%T err=%v", location, provider, err)
				}
				// The error identifies the invalid runtime path and the repository paths.
				bad := base
				if location == "report-only" {
					bad = reports
				}
				canonical, canonErr := executor.CanonicalWorktreePath(bad)
				if canonErr != nil {
					t.Fatal(canonErr)
				}
				sourcePath, canonErr := executor.CanonicalWorktreePath(source)
				if canonErr != nil {
					t.Fatal(canonErr)
				}
				if !strings.Contains(err.Error(), filepath.FromSlash(canonical)) || !strings.Contains(err.Error(), filepath.FromSlash(sourcePath)) || !strings.Contains(err.Error(), "outside") {
					t.Fatalf("startup error does not identify conflicting paths: %v", err)
				}
			}
			if after := cliWorkspaceGit(t, source, "status", "--porcelain"); after != before {
				t.Fatalf("startup changed source: before=%q after=%q", before, after)
			}
			if location == "checkout" || location == "common-dir-only" {
				// Startup validation must not replace the acquisition-time defence.
				ref := executor.LeaseRef{Token: "token", Generation: "generation"}
				bound, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base, SourceRoot: source, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
				if err != nil {
					t.Fatal(err)
				}
				ws, err := bound.Provision(context.Background(), executor.ProvisionOpts{RunID: "fixture-run", TaskID: "task", Lease: ref})
				if err == nil || ws != nil {
					t.Fatalf("Provision admitted repository runtime: workspace=%v err=%v", ws, err)
				}
			}
		})
	}
}
