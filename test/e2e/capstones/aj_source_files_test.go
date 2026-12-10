package capstones

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// ajHarnessGoFiles includes child packages and importable helpers. Fixture
// programs in testdata were never part of the harness-source assertions.
func ajHarnessGoFiles(t *testing.T, repo string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(filepath.Join(repo, "test/e2e"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") {
			rel, err := filepath.Rel(repo, path)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("instrument failure: zero harness Go files")
	}
	return files
}
