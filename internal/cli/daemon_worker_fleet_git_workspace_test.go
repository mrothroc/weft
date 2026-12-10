//go:build unix

package cli

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workerlabels"
)

func TestBuildWorkerProvisionerFleetGit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_DEFAULT_HASH", "sha1")
	runtime := filepath.Join(home, "worker-runtime")
	inputs := runtimepath.CaptureProcess()
	workerInputEnvironment(&inputs, runtimepath.Env, runtime)

	root := t.TempDir()
	checkout := filepath.Join(root, "coordinator-checkout")
	source := filepath.Join(root, "source.git")
	results := filepath.Join(root, "results.git")
	cliWorkspaceGit(t, root, "init", "-b", "main", checkout)
	commit := func(message string) {
		cliWorkspaceGit(t, checkout, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
			"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", message)
	}
	commit("frozen base")
	base := cliWorkspaceGit(t, checkout, "rev-parse", "HEAD")
	binding := executor.RunBinding{
		RunID: "fleet-cli-run", Placement: "pool", Attempt: 1, DispatchedAt: time.Now().UTC(),
		Lease: executor.LeaseRef{Token: "test-grant", Generation: "4"},
	}
	descriptor := executor.FleetGitDescriptor{
		RepositoryID: "fixture", SourceEndpointID: "source", SourceRef: "refs/heads/main", BaseOID: base,
		ResultEndpointID: "results", ResultRef: "refs/heads/weft/results/fleet-cli-run/attempt-1-g4",
	}
	cliWorkspaceGit(t, root, "init", "--bare", source)
	cliWorkspaceGit(t, root, "init", "--bare", results)
	commit("advanced source tip")
	tip := cliWorkspaceGit(t, checkout, "rev-parse", "HEAD")
	cliWorkspaceGit(t, checkout, "push", source, "HEAD:"+descriptor.SourceRef)

	fileURL := func(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }
	fleet := fleetGitWorkspaceInput{config: executor.FleetGitConfig{
		Endpoints: map[string]string{"source": fileURL(source), "results": fileURL(results)},
		Transfer: executor.FleetGitTransferConfig{
			TransferTimeout: 5 * time.Second, VerifyTimeout: 5 * time.Second, Attempts: 2,
			OperationTimeout: 20 * time.Second, RetryBackoff: time.Millisecond,
		},
	}}
	planFor := func(source string, fleet *fleetGitWorkspaceInput) workerWorkspacePlan {
		return workerWorkspacePlan{kind: workspaceManaged, policy: daemon.WorkspacePolicyWorktree, fleetGit: fleet,
			labels: map[string]string{workerlabels.LabelShape: workerlabels.ShapePersistentProject, coreworker.ProjectRootLabel: source},
		}
	}

	t.Run("no descriptor uses local checkout HEAD", func(t *testing.T) {
		provider, err := buildWorkerProvisioner(t.Context(), planFor(checkout, nil), inputs)
		if err != nil {
			t.Fatal(err)
		}
		if executor.RequiresFleetPublication(provider) {
			t.Fatal("local worker provisioner claims fleet publication")
		}
		ws, err := provisionFleetGitTestWorkspace(t, provider, binding, nil)
		if err != nil {
			t.Fatal(err)
		}
		want, err := executor.CanonicalWorktreePath(checkout)
		if err != nil {
			t.Fatal(err)
		}
		if got := cliWorkspaceGit(t, ws.RootDir, "rev-parse", "HEAD"); got != tip || filepath.ToSlash(ws.RepoURL) != want {
			t.Fatalf("local checkout = %q at %s, want %q at %s", ws.RepoURL, got, want, tip)
		}
	})
	t.Run("descriptor uses remote cache and exact base", func(t *testing.T) {
		missingCheckout := filepath.Join(root, "absent-worker-checkout")
		provider, err := buildWorkerProvisioner(t.Context(), planFor(missingCheckout, &fleet), inputs)
		if err != nil {
			t.Fatalf("fleet startup required a local checkout: %v", err)
		}
		scoped, err := provider.(executor.LeaseWorkspaceProvisioner).ScopeManagedLease(binding.Lease, time.Second, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if !executor.RequiresFleetPublication(provider) || !executor.RequiresFleetPublication(scoped) {
			t.Fatal("owned fleet provisioner hides its publication requirement")
		}
		ws, err := provisionFleetGitTestWorkspace(t, provider, binding, &descriptor)
		if err != nil {
			t.Fatal(err)
		}
		if got := cliWorkspaceGit(t, ws.RootDir, "rev-parse", "HEAD"); got != base || ws.ManagedIdentity == nil || ws.ManagedIdentity.BaseCommit != base {
			t.Fatalf("remote worktree HEAD = %s, identity = %+v, want base %s", got, ws.ManagedIdentity, base)
		}
		layout := runtimeLayoutForTest(t, home, inputs.Paths)
		rel, err := filepath.Rel(layout.Root, ws.RepoURL)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("repository %q is outside worker runtime %q: %v", ws.RepoURL, layout.Root, err)
		}
		if rel, err := filepath.Rel(ws.RepoURL, ws.RootDir); err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
			t.Fatalf("worktree %q is inside the repository cache %q: %v", ws.RootDir, ws.RepoURL, err)
		}
	})
	t.Run("missing or invalid lease descriptor never falls back to local checkout", func(t *testing.T) {
		provider, err := buildWorkerProvisioner(t.Context(), planFor(checkout, &fleet), inputs)
		if err != nil {
			t.Fatal(err)
		}
		invalid := descriptor
		invalid.ResultRef = "refs/heads/main"
		for name, input := range map[string]*executor.FleetGitDescriptor{"missing": nil, "invalid": &invalid} {
			if ws, err := provisionFleetGitTestWorkspace(t, provider, binding, input); err == nil {
				t.Errorf("%s fleet descriptor admitted using a local fallback: %s", name, ws.RootDir)
			}
		}
	})
}

func provisionFleetGitTestWorkspace(t *testing.T, provider executor.Provisioner, binding executor.RunBinding, descriptor *executor.FleetGitDescriptor) (*executor.Workspace, error) {
	t.Helper()
	factory, ok := provider.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		t.Fatalf("provider %T cannot scope a managed lease", provider)
	}
	scoped, err := factory.ScopeManagedLease(binding.Lease, time.Second, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := scoped.Provision(t.Context(), executor.ProvisionOpts{
		RunID: binding.RunID, TaskID: "fleet-test", Lease: binding.Lease, Mode: executor.ModeWorktree,
		Run: binding, FleetGit: descriptor,
	})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := scoped.Cleanup(ctx, workspace); err != nil {
			t.Error(err)
		}
	})
	return workspace, nil
}
