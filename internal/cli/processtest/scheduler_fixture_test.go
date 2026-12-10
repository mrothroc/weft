//go:build darwin || linux

package processtest

import (
	"os"
	"path/filepath"
	"testing"
)

func schedulerTestRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func isolateScheduler(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_API_URL", "")
}
