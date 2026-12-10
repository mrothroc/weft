//go:build unix

package adhocstate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func testInputs(t *testing.T) runtimepath.Inputs {
	t.Helper()
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	return runtimepath.Inputs{RuntimeDir: runtimeDir, Home: t.TempDir(), Environment: os.Environ()}
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initRepo(t *testing.T, dir string) {
	t.Helper()
	testGit(t, dir, "init", "-q")
	testGit(t, dir, "config", "user.name", "Fixture")
	testGit(t, dir, "config", "user.email", "fixture@example.invalid")
}

func writeFile(t *testing.T, path string) { writeBody(t, path, "x\n") }

func writeBody(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveProjectUsesItsOwnStore(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	writeFile(t, filepath.Join(root, ".weft", "project-root"))
	state, err := Resolve(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if state.Runtime || state.StoreRoot != state.SourceRoot {
		t.Fatalf("project source was not its own store: %+v", state)
	}
}

func TestResolveNonProjectKeepsStateUnderRuntimeRoot(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	writeFile(t, filepath.Join(root, "source.txt"))
	state, err := Ensure(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Runtime || state.StoreRoot == state.SourceRoot {
		t.Fatalf("non-project source did not key state under runtime: %+v", state)
	}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(state.StoreRoot) != layout.AdhocStateRoots() {
		t.Fatalf("store root %q not under %q", state.StoreRoot, layout.AdhocStateRoots())
	}
	if raw, err := os.ReadFile(filepath.Join(state.StoreRoot, SourceMarkerName)); err != nil || strings.TrimSpace(string(raw)) != state.SourceRoot {
		t.Fatalf("source marker = %q, %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-project source gained .weft: %v", err)
	}
}

func TestResolveStrayWeftCountsAsProject(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	// A stray .weft from an older ad hoc run still counts as project state, so
	// its recorded runs stay recoverable.
	writeFile(t, filepath.Join(root, ".weft", "daemon.db"))
	writeFile(t, filepath.Join(root, ".weft", "daemon.db-enrollment.lock"))
	state, err := Resolve(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if state.Runtime || state.StoreRoot != state.SourceRoot {
		t.Fatalf("stray .weft was not treated as a project: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); err != nil {
		t.Fatalf("stray .weft was disturbed: %v", err)
	}
}

func TestResolveCloudOnlyProjectUsesItsStore(t *testing.T) {
	inputs := testInputs(t)
	main := t.TempDir()
	initRepo(t, main)
	// A cloud-backed project has cloud.yaml and daemon.db but no marker.
	writeFile(t, filepath.Join(main, ".weft", "cloud.yaml"))
	writeFile(t, filepath.Join(main, ".weft", "daemon.db"))
	writeBody(t, filepath.Join(main, ".gitignore"), "/.weft/\n")
	writeFile(t, filepath.Join(main, "source.txt"))
	testGit(t, main, "add", ".")
	testGit(t, main, "commit", "-qm", "initial")
	linked := filepath.Join(t.TempDir(), "linked")
	testGit(t, main, "worktree", "add", "--detach", linked, "HEAD")
	state, err := Resolve(t.Context(), inputs, linked)
	if err != nil {
		t.Fatal(err)
	}
	canonicalMain, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	if state.Runtime || state.StoreRoot != canonicalMain || state.SourceRoot == canonicalMain {
		t.Fatalf("cloud-only worktree did not resolve to the main store: %+v", state)
	}
}

func TestResolveHomeNonEmptyWeftIsNotProject(t *testing.T) {
	inputs := testInputs(t)
	writeFile(t, filepath.Join(inputs.Home, ".weft", "daemon.db"))
	state, err := Ensure(t.Context(), inputs, inputs.Home)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Runtime {
		t.Fatalf("non-empty ~/.weft without a marker was treated as a project: %+v", state)
	}
}

func TestResolveEmptyWeftIsNotProject(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	state, err := Ensure(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Runtime {
		t.Fatalf("empty .weft was treated as a project: %+v", state)
	}
}

func TestResolveSymlinkedWeftIsNotProject(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	real := t.TempDir()
	writeFile(t, filepath.Join(real, "project-root"))
	if err := os.Symlink(real, filepath.Join(root, ".weft")); err != nil {
		t.Fatal(err)
	}
	state, err := Ensure(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Runtime {
		t.Fatalf("symlinked .weft was treated as a project: %+v", state)
	}
}

func TestResolveLinkedWorktreeUsesMainProjectStore(t *testing.T) {
	inputs := testInputs(t)
	main := t.TempDir()
	initRepo(t, main)
	writeFile(t, filepath.Join(main, ".weft", "project-root"))
	writeBody(t, filepath.Join(main, ".gitignore"), "/.weft/\n")
	writeFile(t, filepath.Join(main, "source.txt"))
	testGit(t, main, "add", ".")
	testGit(t, main, "commit", "-qm", "initial")
	linked := filepath.Join(t.TempDir(), "linked")
	testGit(t, main, "worktree", "add", "--detach", linked, "HEAD")
	state, err := Resolve(t.Context(), inputs, linked)
	if err != nil {
		t.Fatal(err)
	}
	canonicalMain, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	if state.Runtime || state.StoreRoot != canonicalMain || state.SourceRoot == canonicalMain {
		t.Fatalf("linked worktree did not resolve to the main project store: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(linked, ".weft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("linked worktree had a .weft: %v", err)
	}
}

func TestResolveMarkerMismatchIsRefused(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	state, err := Ensure(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state.StoreRoot, SourceMarkerName), []byte("/somewhere/else\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = Resolve(t.Context(), inputs, root)
	var mismatch *SourceMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("marker mismatch = %v, want *SourceMismatchError", err)
	}
}

func TestResolveIncompleteMarkerIsTypedAndNamesPath(t *testing.T) {
	inputs := testInputs(t)
	root := t.TempDir()
	initRepo(t, root)
	state, err := Ensure(t.Context(), inputs, root)
	if err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(state.StoreRoot, SourceMarkerName)
	partial := state.SourceRoot[:len(state.SourceRoot)/2]
	for _, tc := range []struct{ name, body string }{
		{"empty", ""},
		{"blank", "\n"},
		{"partial", partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(markerPath, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Resolve(t.Context(), inputs, root)
			var incomplete *SourceMarkerError
			if !errors.As(err, &incomplete) {
				t.Fatalf("incomplete marker = %v, want *SourceMarkerError", err)
			}
			if incomplete.Path != markerPath {
				t.Fatalf("typed error path = %q, want %q", incomplete.Path, markerPath)
			}
			var mismatch *SourceMismatchError
			if errors.As(err, &mismatch) {
				t.Fatalf("incomplete marker was reported as a source mismatch: %v", err)
			}
		})
	}
}
