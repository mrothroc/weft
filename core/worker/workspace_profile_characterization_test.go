package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// Characterizes current behaviour: distinct lease tasks get distinct IDs but
// share the same verbatim project root, including a noncanonical trailing dot.
func TestPersistentProjectCharacterizationLeasesShareVerbatimRoot(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := filepath.Join(t.TempDir(), "repo")
	initGitRepo(t, repo)
	cmd := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initial commit: %v\n%s", err, out)
	}
	root := repo + string(os.PathSeparator) + "."
	p := NewPersistentProjectProvisioner(root)
	var workspaces []*executor.Workspace
	for _, task := range []string{"first", "second"} {
		ws, err := p.Provision(context.Background(), executor.ProvisionOpts{TaskID: task})
		if err != nil {
			t.Fatal(err)
		}
		if ws.RootDir != root || ws.ID != "persistent-"+task {
			t.Fatalf("workspace = %+v, want verbatim root %q and task-derived ID", ws, root)
		}
		workspaces = append(workspaces, ws)
	}
	if workspaces[0].RootDir != workspaces[1].RootDir || workspaces[0].ID == workspaces[1].ID {
		t.Fatalf("want different IDs sharing one root, got %+v and %+v", workspaces[0], workspaces[1])
	}
}
