package processtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

const executionOperatorCanary = "synthetic-broader-operator"

func TestExecutionCredentialPersistenceScanControls(t *testing.T) {
	isolateExecutionCredentialBuild(t)
	self, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	for _, location := range []string{"project", "home", "runtime", "cache", "tmp", "output"} {
		for _, kind := range []string{"issued", "operator"} {
			t.Run(location+"/"+kind, func(t *testing.T) {
				root, home := executionCredentialProject(t, "/not-used", true, true)
				t.Setenv("TMPDIR", t.TempDir())
				t.Setenv("WEFT_API_TOKEN", executionOperatorCanary)
				canary := executionCredentialCanary
				if kind == "operator" {
					canary = executionOperatorCanary
				}
				directory := map[string]string{"project": root, "home": home, "runtime": os.Getenv("WEFT_RUNTIME_DIR"), "cache": os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE"), "tmp": os.Getenv("TMPDIR")}[location]
				output := ""
				if location == "output" {
					output = canary
				} else {
					mustAuthWrite(t, filepath.Join(directory, "planted"), canary)
				}
				command := exec.CommandContext(t.Context(), self, "-test.run=^TestExecutionCredentialPersistenceScanChild$")
				command.Dir = root
				command.Env = append(os.Environ(), "WEFT_TEST_SCAN_CHILD=1", "WEFT_TEST_SCAN_ROOT="+root, "WEFT_TEST_SCAN_OUTPUT="+output)
				captured, err := command.CombinedOutput()
				marker := "token persisted"
				if location == "output" {
					marker = "token in captured output"
				}
				if err == nil || !strings.Contains(string(captured), marker) {
					t.Fatal("scanner failed to detect planted credential at allocated state location")
				}
			})
		}
	}
}
