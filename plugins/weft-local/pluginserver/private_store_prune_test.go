//go:build darwin || linux

package pluginserver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type pausePrivateCleanup struct {
	executor.LeaseWorkspaceProvisioner
}

func (p pausePrivateCleanup) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, now time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, now)
	if err != nil {
		return nil, err
	}
	return pausePrivateCleanup{scoped}, nil
}

func (p pausePrivateCleanup) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	if err := os.WriteFile(filepath.Join(ws.RepoURL, "ready"), []byte(filepath.Dir(ws.RootDir)), 0600); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// Stop a managed run after the release disposition, before physical cleanup.
// SIGKILL by itself never justifies removing an unsettled workspace.
func TestAdhocPrivateStoreKilledRunPrune(t *testing.T) {
	const childKey = "WEFT_TEST_PRIVATE_SLOT"
	if base := os.Getenv(childKey); base != "" {
		source := os.Getenv("WEFT_TEST_PRIVATE_SOURCE")

		_, _, _, a, deps := adhoctest.New(t, false)
		deps.ProjectRoot = source
		a.RuntimeInputs.RuntimeDir = filepath.Dir(base)

		a.Provisioner = func(root string, layout runtimepath.Layout) (executor.Provisioner, error) {
			p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{PrivateStore: true, BaseDir: layout.Workspaces(), SourceRoot: root})
			if err != nil {
				return nil, err
			}
			return pausePrivateCleanup{p.(executor.LeaseWorkspaceProvisioner)}, nil
		}
		in := adhoctest.Input()
		in.Root = source
		out, err := dispatch.NewService(deps).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{}), in)
		t.Fatalf("expected kill during cleanup, got %v %v", out, err)
	}
	t.Setenv("TMPDIR", filepath.Dir(t.TempDir()))
	f := newWorkspacePruneFixture(t)
	if err := os.WriteFile(filepath.Join(f.source, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	pruneGit(t, f.source, "add", "result.txt")
	pruneGit(t, f.source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "seed")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestAdhocPrivateStoreKilledRunPrune$")
	cmd.Env = append(os.Environ(), childKey+"="+f.base, "WEFT_TEST_PRIVATE_SOURCE="+f.source)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	var slot string
	for slot == "" {
		if data, err := os.ReadFile(filepath.Join(f.source, "ready")); err == nil {
			slot = string(data)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	root, err := os.OpenRoot(f.base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	relative, err := filepath.Rel(f.base, slot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(filepath.Join(relative, "private.git", "HEAD")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("child exited normally")
	}
	entries, err := executor.DiscoverManagedWorktrees(ctx, f.base, f.source)
	if err != nil || len(entries) != 1 || entries[0].Record == nil || !entries[0].Record.PrivateStore || entries[0].Record.RecoveryDisposition != executor.WorktreeCleanupReady {
		t.Fatalf("discovery: %+v %v", entries, err)
	}
	f.start(t)
	if _, err := root.Lstat(relative); !os.IsNotExist(err) {
		t.Fatalf("private allocation survived prune: %v", err)
	}
}
