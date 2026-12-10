package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// initGitRepo creates a minimal git repo at path. Skips the test if `git`
// is not on PATH so unit suites stay portable.
func initGitRepo(t *testing.T, path string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git not available: %v", err)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	cmd := exec.Command("git", "-C", path, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}
}

func TestPersistentProjectProvisioner_ProvisionReturnsProjectRoot(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "example-cloud")
	initGitRepo(t, repoDir)

	prov := NewPersistentProjectProvisioner(repoDir)
	ws, err := prov.Provision(context.Background(), executor.ProvisionOpts{
		TaskID: "task-123",
	})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if ws == nil {
		t.Fatal("workspace is nil")
	}
	if ws.RootDir != repoDir {
		t.Fatalf("RootDir = %q, want %q (must be project_root, not a tmp dir)", ws.RootDir, repoDir)
	}
	if ws.TaskID != "task-123" {
		t.Errorf("TaskID = %q, want %q", ws.TaskID, "task-123")
	}
}

func TestPersistentProjectProvisioner_ProvisionDoesNotCreateTempDir(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "example-cloud")
	initGitRepo(t, repoDir)

	// Snapshot a private temp root so concurrent packages cannot change the
	// counts. The repository was created outside this root before redirecting
	// the platform's temp environment variables.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	tmpRoot := os.TempDir()
	beforeWeftWS := matchingEntries(t, tmpRoot, "weft-ws-")
	beforeWeftWT := matchingEntries(t, tmpRoot, "weft-wt-")

	prov := NewPersistentProjectProvisioner(repoDir)
	ws, err := prov.Provision(context.Background(), executor.ProvisionOpts{TaskID: "t1"})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if ws.RootDir != repoDir {
		t.Fatalf("RootDir = %q, want %q (must be unchanged project_root)", ws.RootDir, repoDir)
	}

	afterWeftWS := matchingEntries(t, tmpRoot, "weft-ws-")
	afterWeftWT := matchingEntries(t, tmpRoot, "weft-wt-")
	if len(afterWeftWS) != len(beforeWeftWS) {
		t.Fatalf("persistent provisioner created weft-ws-* tmp dirs: before=%d after=%d", len(beforeWeftWS), len(afterWeftWS))
	}
	if len(afterWeftWT) != len(beforeWeftWT) {
		t.Fatalf("persistent provisioner created weft-wt-* tmp dirs: before=%d after=%d", len(beforeWeftWT), len(afterWeftWT))
	}
}

func matchingEntries(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Tmp dir may not exist on some hosts; treat as empty.
		return nil
	}
	var hits []string
	for _, e := range entries {
		if len(e.Name()) >= len(prefix) && e.Name()[:len(prefix)] == prefix {
			hits = append(hits, e.Name())
		}
	}
	return hits
}

func TestPersistentProjectProvisioner_CleanupPreservesWorktree(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "example-cloud")
	initGitRepo(t, repoDir)
	// Drop a sentinel file so we can verify cleanup didn't blow it away.
	sentinel := filepath.Join(repoDir, "do-not-delete.txt")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	prov := NewPersistentProjectProvisioner(repoDir)
	ws, err := prov.Provision(context.Background(), executor.ProvisionOpts{TaskID: "t1"})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if err := prov.Cleanup(context.Background(), ws); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("sentinel missing after cleanup; persistent worktree must be preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		t.Fatalf(".git missing after cleanup; persistent worktree must be preserved: %v", err)
	}
	// AC3: Cleanup must not remove the project root itself. Stat of a child
	// can pass if a replacement directory is created; the root path must remain.
	if ws.RootDir != repoDir {
		t.Fatalf("RootDir = %q, want project root %q", ws.RootDir, repoDir)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatalf("persistent project root removed by Cleanup: %v", err)
	}
}

// TestPersistentProjectProvisioner_DoesNotVerifyTeardown pins the production
// type, not a test double. Implementing TeardownVerifier would restore the
// false teardown warning on every persistent-project run and pressure a
// no-op Cleanup toward deleting the developer's checkout.
func TestPersistentProjectProvisioner_DoesNotVerifyTeardown(t *testing.T) {
	p := NewPersistentProjectProvisioner(t.TempDir())
	if _, ok := any(p).(executor.TeardownVerifier); ok {
		t.Fatal("PersistentProjectProvisioner implements TeardownVerifier; that restores the false teardown warning on every persistent-project run and pressures no-op Cleanup toward deletion")
	}
}

func TestPersistentProjectProvisioner_RejectsEmptyProjectRoot(t *testing.T) {
	prov := NewPersistentProjectProvisioner("")
	_, err := prov.Provision(context.Background(), executor.ProvisionOpts{TaskID: "t1"})
	if err == nil {
		t.Fatal("expected Provision with empty project_root to fail")
	}
}

func TestPersistentProjectProvisioner_RejectsNonGitDirectory(t *testing.T) {
	plainDir := t.TempDir() // exists but not a git repo
	prov := NewPersistentProjectProvisioner(plainDir)
	_, err := prov.Provision(context.Background(), executor.ProvisionOpts{TaskID: "t1"})
	if err == nil {
		t.Fatal("expected Provision against non-git directory to fail")
	}
}

func TestPersistentProjectProvisioner_RejectsMidRebase(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "example-cloud")
	initGitRepo(t, repoDir)
	// Simulate an in-progress rebase by creating the marker directory git uses.
	if err := os.MkdirAll(filepath.Join(repoDir, ".git", "rebase-merge"), 0o755); err != nil {
		t.Fatalf("create rebase-merge: %v", err)
	}
	prov := NewPersistentProjectProvisioner(repoDir)
	_, err := prov.Provision(context.Background(), executor.ProvisionOpts{TaskID: "t1"})
	if err == nil {
		t.Fatal("expected Provision against mid-rebase worktree to fail")
	}
}

// Sanity: provisioner satisfies the executor.Provisioner contract used by the
// runtime so it can be substituted for the existing tarball/tmpdir provisioners.
func TestPersistentProjectProvisioner_ImplementsProvisionerInterface(t *testing.T) {
	var _ executor.Provisioner = NewPersistentProjectProvisioner("/tmp/whatever")
}

func TestPersistentProjectProvisionerRequiresDeclaredAdmission(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	original := NewPersistentProjectProvisioner(root)
	port, ok := any(original).(interface {
		WithRequiredAdmission(func(context.Context, executor.ProvisionOpts) error) (*PersistentProjectProvisioner, error)
	})
	if !ok {
		t.Fatal("persistent provisioner lacks required admission copy")
	}
	if p, err := port.WithRequiredAdmission(nil); err == nil || p != nil {
		t.Fatal("nil required callback accepted")
	}
	denied := errors.New("typed-admission-refusal")
	calls := 0
	bound, err := port.WithRequiredAdmission(func(context.Context, executor.ProvisionOpts) error { calls++; return denied })
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ws, err := bound.Provision(t.Context(), executor.ProvisionOpts{TaskID: "task"})
		if ws != nil || !errors.Is(err, denied) {
			t.Fatal("required admission bypassed", err)
		}
	}
	if calls != 2 {
		t.Fatal("admission cached across leases")
	}
	if ws, err := original.Provision(t.Context(), executor.ProvisionOpts{TaskID: "unbound-library"}); err != nil || ws == nil {
		t.Fatal("unbound compatibility changed", err)
	}
}
