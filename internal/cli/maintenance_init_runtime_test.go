package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0RuntimeEnrollmentDoesNotPreinitializeProject(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	t.Chdir(root)
	t.Cleanup(stubLookPath(t, nil))
	_, finish, err := maintenance.StartHost(t.Context(), root, "cli-start")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := finish(); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(filepath.Join(root, ".weft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup preinitialized source: %v", err)
	}
	command := &cobra.Command{}
	var output strings.Builder
	command.SetOut(&output)
	if err := runInit(command, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "config.json")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Already initialized") {
		t.Fatal(output.String())
	}
}
