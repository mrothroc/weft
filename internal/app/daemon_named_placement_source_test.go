package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamedPlacementSourceRevisionUsesProjectHEAD(t *testing.T) {
	source := struct {
		SourceRevision func(context.Context, string) (string, error)
	}{gitSourceRevision}
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git %v: %v\n%s", args, err, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	if _, err := source.SourceRevision(t.Context(), root); err == nil {
		t.Fatal("source resolver accepted a non-repository")
	}
	runGit("init", "-q")
	if _, err := source.SourceRevision(t.Context(), root); err == nil {
		t.Fatal("source resolver accepted an unborn HEAD")
	}
	tree := runGit("write-tree")
	head := runGit("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", tree, "-m", "fixture")
	runGit("update-ref", "HEAD", head)
	if got, err := source.SourceRevision(t.Context(), root); got != head || err != nil {
		t.Fatalf("source revision = %q, %v, want %q", got, err, head)
	}
	t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
	if _, err := source.SourceRevision(t.Context(), t.TempDir()); err == nil {
		t.Fatal("source resolver accepted a repository outside the project root")
	}
}
