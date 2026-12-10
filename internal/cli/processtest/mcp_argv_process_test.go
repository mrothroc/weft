package processtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestMCPSyntaxBinaryExit(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := filepath.Join(t.TempDir(), "weft")
	build := cliartifact.OwnedGoCommand(t, nil, "build", "-o", binary, "./cmd/weft")
	build.Dir = cliartifact.RepositoryPath(".")
	if out, err := cliartifact.RunSharedCompile(t.Context(), build); err != nil {
		t.Fatalf("build weft: %v\n%s", err, out)
	}
	dir := t.TempDir()
	cmd := exec.Command(binary, "tasks", "action=create", "project_id=X", "title=Y")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+dir, "WEFT_API_URL=", "WEFT_API_KEY=", "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(dir, "cache"))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("MCP argv exited 0: %s", out)
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 || !strings.Contains(string(out), "that is MCP syntax; the CLI equivalent is `weft tasks create --project-id") {
		t.Fatalf("err=%v output=%s", err, out)
	}
	t.Logf("built weft: exit=%d; %s", exit.ExitCode(), out)
}
