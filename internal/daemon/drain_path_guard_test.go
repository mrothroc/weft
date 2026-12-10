package daemon

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoDaemonInProcessDrainGuard(t *testing.T) {
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := fs.ReadFile(root.FS(), path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "drainAttemptSource") {
			t.Errorf("%s: removed in-process daemon drain owner returned", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
