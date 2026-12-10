package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0HeadlessMissingLogPathHasNoSideEffects(t *testing.T) {
	root := t.TempDir()
	runtime := runtimeenv.SetRuntimeRoot(t)
	t.Chdir(root)
	command := &cobra.Command{}
	command.SetContext(t.Context())
	err := runHeadlessWorkerChild(command, "child", "", captureFixtureInputs().Inputs)
	if err == nil || !strings.Contains(err.Error(), "requires a log path") {
		t.Fatalf("wrong argument refusal: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("argument refusal allocated source state: %v", entries)
	}
	entries, err = os.ReadDir(runtime)
	if err != nil || len(entries) != 0 {
		t.Fatalf("argument refusal allocated runtime state: %v %v", entries, err)
	}
}
