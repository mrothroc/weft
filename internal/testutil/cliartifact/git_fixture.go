package cliartifact

import (
	"os"
	"os/exec"
	"testing"
)

// initGitRepo creates a minimal git repo at path. Skips the test if `git`
// is not on PATH.
func initGitRepoForCLI(t *testing.T, path string) {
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

// InitGitRepoForCLI delegates to the one preserved git fixture.
func InitGitRepoForCLI(t *testing.T, path string) {
	t.Helper()
	initGitRepoForCLI(t, path)
}
