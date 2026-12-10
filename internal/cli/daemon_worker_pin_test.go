package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withTempPinDir redirects workerPinPathFn to a per-test directory so the
// suite never touches the user's real ~/.weft/. Returns the directory the
// pins land in so tests can assert on raw filesystem state.
func withTempPinDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	prev := workerPinPathFn
	workerPinPathFn = func(workerID string) (string, error) {
		return filepath.Join(dir, workerID+workerProjectRootPinExt), nil
	}
	t.Cleanup(func() { workerPinPathFn = prev })
	return dir
}

// TestPinWorkerProjectRoot_FirstStart writes the pin on first start when the
// file does not exist yet. The second call with the same root is a no-op.
func TestPinWorkerProjectRoot_FirstStart(t *testing.T) {
	withTempPinDir(t)
	root := t.TempDir()
	workerID := "weft-worker-test-host"

	if err := pinWorkerProjectRoot(workerID, root); err != nil {
		t.Fatalf("first pinWorkerProjectRoot: %v", err)
	}

	pin, err := ReadWorkerProjectRootPin(workerID)
	if err != nil {
		t.Fatalf("ReadWorkerProjectRootPin: %v", err)
	}
	if pin != root {
		t.Fatalf("pin = %q, want %q", pin, root)
	}

	// Second call with same root: no-op, no error.
	if err := pinWorkerProjectRoot(workerID, root); err != nil {
		t.Fatalf("second pinWorkerProjectRoot: %v", err)
	}
}

// TestPinWorkerProjectRoot_DriftRefuses reproduces the cross-repo drift incident
// shape: the same WorkerID is re-registered with a different project_root, so
// the resolved root disagrees with the persisted pin. The pin must refuse the
// start with an actionable error.
func TestPinWorkerProjectRoot_DriftRefuses(t *testing.T) {
	withTempPinDir(t)
	repoA := t.TempDir()
	repoB := t.TempDir()
	workerID := "weft-worker-test-host.example"

	// First start binds the worker to repo A.
	if err := pinWorkerProjectRoot(workerID, repoA); err != nil {
		t.Fatalf("pin repoA: %v", err)
	}

	// Operator restarts the daemon from repo B (or anywhere whose
	// findProjectRoot resolves to repoB). The same WorkerID is now
	// trying to re-bind to repo B — the cross-repo drift scenario.
	err := pinWorkerProjectRoot(workerID, repoB)
	if err == nil {
		t.Fatal("expected drift error, got nil")
	}

	var drift *errProjectRootDrift
	if !errors.As(err, &drift) {
		t.Fatalf("expected *errProjectRootDrift, got %T: %v", err, err)
	}
	if drift.workerID != workerID {
		t.Errorf("drift.workerID = %q, want %q", drift.workerID, workerID)
	}
	if drift.pinned != repoA {
		t.Errorf("drift.pinned = %q, want %q", drift.pinned, repoA)
	}
	if drift.resolved != repoB {
		t.Errorf("drift.resolved = %q, want %q", drift.resolved, repoB)
	}

	// Error message must surface both paths and the remediation
	// commands so the operator can act without reading source.
	msg := err.Error()
	for _, want := range []string{
		workerID,
		repoA,
		repoB,
		".project_root",
		"cd ",
		"--rebind-project-root",
		"cross-repo leak",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error message missing %q\nfull message:\n%s", want, msg)
		}
	}

	// Pin file is unchanged after a refused start — we must not silently
	// rebind. An explicit registration rebind is required to change it.
	stillPinned, err := ReadWorkerProjectRootPin(workerID)
	if err != nil {
		t.Fatalf("ReadWorkerProjectRootPin after drift: %v", err)
	}
	if stillPinned != repoA {
		t.Errorf("pin mutated after refused start: got %q, want %q", stillPinned, repoA)
	}
}

// TestPinWorkerProjectRoot_RebindAfterClear verifies the operator's escape
// hatch: deleting the pin file allows a fresh root to bind. Registration also provides an explicit guarded rebind path.
func TestPinWorkerProjectRoot_RebindAfterClear(t *testing.T) {
	pinDir := withTempPinDir(t)
	repoA := t.TempDir()
	repoB := t.TempDir()
	workerID := "weft-worker-rebind"

	if err := pinWorkerProjectRoot(workerID, repoA); err != nil {
		t.Fatalf("pin repoA: %v", err)
	}
	pinPath := filepath.Join(pinDir, workerID+workerProjectRootPinExt)
	if err := os.Remove(pinPath); err != nil {
		t.Fatalf("removing pin: %v", err)
	}

	if err := pinWorkerProjectRoot(workerID, repoB); err != nil {
		t.Fatalf("re-pin repoB: %v", err)
	}
	got, err := ReadWorkerProjectRootPin(workerID)
	if err != nil {
		t.Fatalf("ReadWorkerProjectRootPin: %v", err)
	}
	if got != repoB {
		t.Errorf("pin = %q, want %q", got, repoB)
	}
}

// TestPinWorkerProjectRoot_NoopParams verifies the function is a no-op when
// either workerID or root is empty — paths that don't have a real worktree
// (generate-config, dry-run, tests) or that have not yet resolved a stable
// identity must not write to ~/.weft/.
func TestPinWorkerProjectRoot_NoopParams(t *testing.T) {
	pinDir := withTempPinDir(t)
	if err := pinWorkerProjectRoot("", "/some/root"); err != nil {
		t.Fatalf("empty workerID should be no-op, got %v", err)
	}
	if err := pinWorkerProjectRoot("workerID", ""); err != nil {
		t.Fatalf("empty root should be no-op, got %v", err)
	}

	entries, err := os.ReadDir(pinDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadDir pinDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected no pin files written, got %d entries", len(entries))
	}
}

// TestReadWorkerProjectRootPin_Missing returns empty string when no pin
// exists yet — the fresh-worker state where there is nothing to mismatch.
func TestReadWorkerProjectRootPin_Missing(t *testing.T) {
	withTempPinDir(t)
	got, err := ReadWorkerProjectRootPin("nonexistent-worker")
	if err != nil {
		t.Fatalf("ReadWorkerProjectRootPin missing: %v", err)
	}
	if got != "" {
		t.Errorf("missing pin = %q, want empty", got)
	}
}

// TestReadWorkerProjectRootPin_EmptyWorkerID returns ("", nil) for an empty
// WorkerID — the daemon `workers` CLI calls this for local workers that
// don't have a stable remote WorkerID, and must not error out.
func TestReadWorkerProjectRootPin_EmptyWorkerID(t *testing.T) {
	withTempPinDir(t)
	got, err := ReadWorkerProjectRootPin("")
	if err != nil {
		t.Fatalf("ReadWorkerProjectRootPin(empty): %v", err)
	}
	if got != "" {
		t.Errorf("empty workerID pin = %q, want empty", got)
	}
}
