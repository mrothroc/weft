package processtest

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func cliWorkspaceGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func committedRuntimeSource(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "source")
	cliartifact.InitGitRepoForCLI(t, repo)
	cliWorkspaceGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
	return repo
}
