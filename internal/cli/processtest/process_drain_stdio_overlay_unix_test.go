//go:build unix

package processtest

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestProcessDrainStdioHelperThroughSymlink(t *testing.T) {
	root, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "checkout")
	if err = os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	binary := buildProcessDrainStdioHelperAt(t, alias)
	list := cliartifact.InOriginalCLIDir(exec.CommandContext(t.Context(), binary, "-test.list=^TestProcessDrainStdioHelper$"))
	output, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("list provider helper: %v: %s", err, output)
	}
	if !slices.Contains(strings.Fields(string(output)), "TestProcessDrainStdioHelper") {
		t.Fatalf("overlay omitted protocol helper through symlink: %s", output)
	}
	child := cliartifact.InOriginalCLIDir(exec.CommandContext(t.Context(), binary, "-test.run=^TestProcessDrainStdioHelper$"))
	child.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "WEFT_PROCESS_DRAIN_PROBE=") })
	var stdout, stderr bytes.Buffer
	child.Stdout = &stdout
	child.Stderr = &stderr
	err = child.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "missing process-drain helper control") {
		t.Fatalf("non-protocol launch leaked testing output: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
}
