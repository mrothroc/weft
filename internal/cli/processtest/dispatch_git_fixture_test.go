//go:build darwin || linux

package processtest

import (
	"os/exec"
	"strings"
	"testing"
)

func cliFixtureGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}
