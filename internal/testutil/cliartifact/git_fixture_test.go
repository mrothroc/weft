package cliartifact

import (
	"os/exec"
	"strings"
	"testing"
)

// TestInitGitRepoForCLIDisablesBackgroundMaintenance pins the fixture repo's
// local config so no later command starts a detached maintenance run whose
// .git/objects/maintenance.lock would mutate a whole-checkout snapshot.
func TestInitGitRepoForCLIDisablesBackgroundMaintenance(t *testing.T) {
	repo := t.TempDir()
	InitGitRepoForCLI(t, repo)
	for key, want := range map[string]string{"maintenance.auto": "false", "gc.auto": "0"} {
		out, err := exec.Command("git", "-C", repo, "config", "--local", "--get", key).Output()
		if err != nil {
			t.Fatalf("git config --local --get %s: %v", key, err)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Fatalf("git config %s = %q, want %q", key, got, want)
		}
	}
}
