package processtest

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func buildProcessDrainStdioHelperAt(t *testing.T, root string) string {
	t.Helper()
	// The shared build is keyed on the repository. root names that repository,
	// by any path, including through a symlink.
	want, err := filepath.EvalSymlinks(cliartifact.RepositoryPath("."))
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("process-drain helper root %s is not the repository %s", got, want)
	}
	// One shared, cached build per gate, under the artifact cache's compile
	// admission, warmed once.
	overlay := map[string][]byte{"plugins/weft-local/pluginserver/process_drain_stdio_probe_test.go": []byte(processDrainStdioHelper)}
	binary := cliartifact.SharedArtifact(t, "./plugins/weft-local/pluginserver", []string{"test", "-c", "-p", "2"}, overlay, []string{"-test.run=^$"})
	list := cliartifact.InOriginalCLIDir(exec.CommandContext(t.Context(), binary, "-test.list=^TestProcessDrainStdioHelper$"))
	listed, err := list.CombinedOutput()
	if err != nil || !slices.Contains(strings.Fields(string(listed)), "TestProcessDrainStdioHelper") {
		t.Fatalf("built provider is missing protocol helper: %v\n%s", err, listed)
	}
	return binary
}
