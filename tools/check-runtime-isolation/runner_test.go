//go:build darwin || linux

package isolation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests drive the repository-owned per-run HOME runner as a subprocess.
// Every home they ask the runner to create lives under a temp parent named
// homes.noindex, never the operator's real HOME. The refusals happen before
// check.py runs; the positive control runs the real checker.

// noindexParent returns a fresh directory whose basename ends in ".noindex",
// the Spotlight-exclusion precaution the runner requires. The temp base is
// symlink-resolved (macOS /var -> /private/var) so the home the runner creates
// matches the path the test asserts: the checker's identity probe refuses a
// home reached through a symlinked ancestor.
func noindexParent(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "homes.noindex")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	return parent
}

// runIsolated invokes run-isolated with the given home and command, returning
// combined output and the exit status.
func runIsolated(t *testing.T, home string, command ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("python3", append([]string{"run-isolated", home}, command...)...) //nolint:gosec // Test-controlled literals and temp paths, never external input.
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("run-isolated did not start: %v\n%s", err, out)
	}
	return string(out), exitErr.ExitCode()
}

// TestRunIsolatedRefusesRealHome proves the runner never treats the invoking
// user's real HOME as the per-run home.
func TestRunIsolatedRefusesRealHome(t *testing.T) {
	realHome := os.Getenv("HOME")
	if realHome == "" {
		t.Skip("HOME is unset")
	}
	out, code := runIsolated(t, realHome, "true")
	if code == 0 {
		t.Fatalf("runner accepted the real HOME %q", realHome)
	}
	if !strings.Contains(out, "real HOME") {
		t.Fatalf("refusal did not name the real HOME:\n%s", out)
	}
}

// TestRunIsolatedRefusesExistingDirectory proves the runner owns leaf creation:
// an already-existing home is refused rather than reused.
func TestRunIsolatedRefusesExistingDirectory(t *testing.T) {
	home := filepath.Join(noindexParent(t), "already-there")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	out, code := runIsolated(t, home, "true")
	if code == 0 {
		t.Fatalf("runner accepted an existing directory")
	}
	if !strings.Contains(out, "already exists") {
		t.Fatalf("refusal did not name the existing directory:\n%s", out)
	}
}

// TestRunIsolatedRefusesRelativeHome proves a relative path is rejected.
func TestRunIsolatedRefusesRelativeHome(t *testing.T) {
	out, code := runIsolated(t, "relative-home", "true")
	if code == 0 {
		t.Fatalf("runner accepted a relative home")
	}
	if !strings.Contains(out, "absolute") {
		t.Fatalf("refusal did not name the absolute-path requirement:\n%s", out)
	}
}

// TestRunIsolatedRefusesNonNoindexParent proves the Spotlight precaution is
// enforced: a home whose parent does not end in ".noindex" is refused.
func TestRunIsolatedRefusesNonNoindexParent(t *testing.T) {
	home := filepath.Join(t.TempDir(), "plain-parent", "home")
	out, code := runIsolated(t, home, "true")
	if code == 0 {
		t.Fatalf("runner accepted a non-.noindex parent")
	}
	if !strings.Contains(out, "noindex") {
		t.Fatalf("refusal did not name the .noindex requirement:\n%s", out)
	}
}

// TestRunIsolatedPositiveControl is the acceptance-criteria positive control:
// under the runner, a clean command reports OK and a command writing
// $HOME/.weft reports isolation FAILED with the typed finding. It also pins the
// exported environment (HOME redirected, WEFT_RUNTIME_DIR unset, Go caches kept
// outside the fresh home) and the 0700 mode of the created home.
func TestRunIsolatedPositiveControl(t *testing.T) {
	parent := noindexParent(t)

	t.Run("clean", func(t *testing.T) {
		home := filepath.Join(parent, "clean")
		script := "import os, stat; " +
			"print('CHILD_HOME=' + os.environ['HOME']); " +
			"print('CHILD_MODE=' + oct(stat.S_IMODE(os.stat(os.environ['HOME']).st_mode))); " +
			"print('CHILD_RUNTIME_SET=' + str('WEFT_RUNTIME_DIR' in os.environ)); " +
			"print('CHILD_GOCACHE=' + os.environ['GOCACHE']); " +
			"print('CHILD_GOMODCACHE=' + os.environ['GOMODCACHE'])"
		out, code := runIsolated(t, home, "python3", "-c", script)
		if code != 0 {
			t.Fatalf("clean run rc=%d, want 0\n%s", code, out)
		}
		if !strings.Contains(out, "weft home isolation OK") {
			t.Fatalf("clean run did not report OK:\n%s", out)
		}
		if !strings.Contains(out, "CHILD_HOME="+home) {
			t.Fatalf("child HOME was not redirected to the per-run home:\n%s", out)
		}
		if !strings.Contains(out, "CHILD_MODE=0o700") {
			t.Fatalf("per-run home was not created 0700:\n%s", out)
		}
		if !strings.Contains(out, "CHILD_RUNTIME_SET=False") {
			t.Fatalf("WEFT_RUNTIME_DIR was not unset for the child:\n%s", out)
		}
		// The Go caches must be pinned to the invoking user's real locations,
		// not move under the fresh home: a cold cache per run is the cost this
		// runner exists to avoid.
		if line := childLine(out, "CHILD_GOCACHE="); line == "" || strings.HasPrefix(line, home) {
			t.Fatalf("GOCACHE was not pinned outside the per-run home (got %q):\n%s", line, out)
		}
		if line := childLine(out, "CHILD_GOMODCACHE="); line == "" || strings.HasPrefix(line, home) {
			t.Fatalf("GOMODCACHE was not pinned outside the per-run home (got %q):\n%s", line, out)
		}
	})

	t.Run("leak", func(t *testing.T) {
		home := filepath.Join(parent, "leak")
		script := "from pathlib import Path; import os; " +
			"p = Path(os.environ['HOME']) / '.weft'; p.mkdir(parents=True); (p / 'leak').write_text('x')"
		out, code := runIsolated(t, home, "python3", "-c", script)
		if code != 1 {
			t.Fatalf("leaking run rc=%d, want 1\n%s", code, out)
		}
		if !strings.Contains(out, "weft_home_isolation_created") {
			t.Fatalf("leaking run did not report the typed created finding:\n%s", out)
		}
		if !strings.Contains(out, "FAILED") {
			t.Fatalf("leaking run did not report isolation FAILED:\n%s", out)
		}
	})
}

// TestRunIsolatedClearsAmbientOverrides proves the launcher removes both the
// disposable runtime override and the persistent authority-root override from
// the child environment, even when the caller exported them. TestRunIsolatedPositiveControl
// is the existing end-to-end control that WEFT_RUNTIME_DIR reaches the child
// unset; this test adds WEFT_ADHOC_AUTHORITY_ROOT and exports both at launch.
func TestRunIsolatedClearsAmbientOverrides(t *testing.T) {
	parent := noindexParent(t)
	home := filepath.Join(parent, "overrides")
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "operator-runtime"))
	t.Setenv("WEFT_ADHOC_AUTHORITY_ROOT", filepath.Join(t.TempDir(), "operator-authority"))
	script := "import os; " +
		"print('CHILD_RUNTIME_SET=' + str('WEFT_RUNTIME_DIR' in os.environ)); " +
		"print('CHILD_AUTHORITY_SET=' + str('WEFT_ADHOC_AUTHORITY_ROOT' in os.environ))"
	out, code := runIsolated(t, home, "python3", "-c", script)
	if code != 0 {
		t.Fatalf("run rc=%d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "CHILD_RUNTIME_SET=False") {
		t.Fatalf("WEFT_RUNTIME_DIR reached the child:\n%s", out)
	}
	if !strings.Contains(out, "CHILD_AUTHORITY_SET=False") {
		t.Fatalf("WEFT_ADHOC_AUTHORITY_ROOT reached the child:\n%s", out)
	}
}

// childLine returns the value printed for one CHILD_* marker, or "" when the
// child never printed it.
func childLine(out, marker string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, marker) {
			return strings.TrimPrefix(line, marker)
		}
	}
	return ""
}
