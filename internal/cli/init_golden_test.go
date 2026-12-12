package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestInitDefaultOutputGolden pins init's default (non-interactive) output
// byte for byte: a CLI-only user sees what init created, one pointer to the
// executor guide, and the next command to run. Executor-detection JSON and the
// MCP install guidance belong to `weft docs get --topic multi-executor` and
// `weft install`, not to init's default output.
//
// The mode is non-interactive, the mode tests and agents run in. The only
// normalization is the temp project path:
// stubLookPath forces isInteractiveFunc to false.
func TestInitDefaultOutputGolden(t *testing.T) {
	cleanup := stubLookPath(t, map[string]string{"codex": "/opt/bin/codex", "pi": "/opt/bin/pi"})
	defer cleanup()

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(buf.String(), cwd, "<PROJECT>")

	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	golden, err := os.ReadFile(filepath.Join(filepath.Dir(here), "testdata", "init_default_output.golden"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if got != string(golden) {
		t.Errorf("init default output diverged from golden.\n--- got ---\n%s\n--- want ---\n%s", got, golden)
	}
}
