package adhoclease_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestWorkspaceGuardRefusesRetiredGrant(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	root := g.SourceRoot
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %v %s", err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(root, "content"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: root, BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	guarded := f.store.GuardWorkspace(g, p.(executor.LeaseWorkspaceProvisioner))
	guarded, err = guarded.ScopeManagedLease(g.Run.Lease, g.Cadence, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	opts := executor.ProvisionOpts{RunID: g.Run.RunID, Lease: g.Run.Lease, Mode: executor.ModeWorktree}
	ws, err := guarded.Provision(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	if err := guarded.Cleanup(ctx, ws); err == nil {
		t.Fatal("retired grant removed its workspace")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal("retired workspace disappeared")
	}
	if _, err := guarded.Provision(ctx, opts); err == nil {
		t.Fatal("retired grant provisioned another workspace")
	}
	if err := guarded.RecordWorkspaceRenewal(ctx, ws, g.Run.Lease, time.Now()); err == nil {
		t.Fatal("retired grant advanced workspace renewal")
	}
}
