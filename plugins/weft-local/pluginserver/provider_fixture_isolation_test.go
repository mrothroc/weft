package pluginserver_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestProviderFixturesOwnHomeAliases(t *testing.T) {
	t.Parallel()
	home := os.Getenv("HOME")
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(base, home)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || os.Getenv(runtimeenv.MarkerEnv) != "1" || os.Getenv("WEFT_HOME") != filepath.Join(home, ".weft") {
		t.Fatal("provider subprocess fixtures do not own private HOME and WEFT_HOME")
	}
}
