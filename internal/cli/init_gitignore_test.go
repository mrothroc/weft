package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestWeftInit_WritesStateGitignore pins the version-control posture of a new
// project: init writes .weft/.gitignore so the live databases, credentials and
// runtime state stay out of Git while the shareable project files stay
// visible, and its output names the .gitignore it wrote while leaving weft
// install's MCP detail to weft install.
func TestWeftInit_WritesStateGitignore(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)
	gitRun(t, tmpDir, "init", "-q")

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	weftDir := filepath.Join(tmpDir, ".weft")
	if !regularProjectEntry(weftDir, ".gitignore") {
		t.Fatal("init did not write .weft/.gitignore")
	}
	for _, name := range []string{"sdlc.db", "sdlc.db-wal", "sdlc.db-shm", "daemon.db", "quest.db", "project-store.lock", "auth.json", "config.json", "runtime/workers/w.json", "workflows/default.yaml"} {
		if !gitIgnored(t, tmpDir, filepath.Join(".weft", name)) {
			t.Errorf(".weft/%s should be ignored", name)
		}
	}
	for _, name := range []string{".gitignore", "process.yaml", "doc-generators.yaml"} {
		if gitIgnored(t, tmpDir, filepath.Join(".weft", name)) {
			t.Errorf(".weft/%s should stay visible to Git", name)
		}
	}

	output := buf.String()
	if !strings.Contains(output, ".weft/.gitignore") {
		t.Errorf("init output should mention .weft/.gitignore, got: %s", output)
	}
	for _, absent := range []string{".mcp.json", ".claude/.weft-managed-index.json", "weft install"} {
		if strings.Contains(output, absent) {
			t.Errorf("init output should leave %q to weft install, got: %s", absent, output)
		}
	}
}

// TestWeftInit_KeepsExistingStateGitignore pins that init never overwrites a
// .weft/.gitignore the project already has.
func TestWeftInit_KeepsExistingStateGitignore(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	custom := []byte("# project-owned\nsdlc.db*\n")
	if err := os.WriteFile(filepath.Join(weftDir, ".gitignore"), custom, 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(weftDir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(custom) {
		t.Errorf(".weft/.gitignore was rewritten: %q", got)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// gitIgnored reports whether Git would ignore path; the path need not exist.
func gitIgnored(t *testing.T, dir, path string) bool {
	t.Helper()
	cmd := exec.Command("git", "check-ignore", "-q", "--no-index", path)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	err := cmd.Run()
	if err == nil {
		return true
	}
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
		return false
	}
	t.Fatalf("git check-ignore %s: %v", path, err)
	return false
}
