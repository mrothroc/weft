package pluginserver

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/workspacebinding"
)

func schedulerPrivateHome(t testing.TB) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"HOME": home, "USERPROFILE": home, "WEFT_HOME": filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cache")} {
		t.Setenv(key, value)
	}
	path, err := workspacebinding.FilePath()
	if err != nil || path != filepath.Join(home, ".weft", "workspace-bindings.json") {
		t.Fatalf("fixture workspace binding path escaped private HOME: %s %v", path, err)
	}
}
