package runtime

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
)

type runtimeManifestEntry struct {
	Mode     fs.FileMode
	Modified int64
	Bytes    []byte
	Target   string
}
type runtimeManifest map[string]runtimeManifestEntry

// WalkDir and Lstat do not follow links. Include directories (including the
// sentinel root) so create/delete in an existing directory changes its mtime.
// This is an observation, not a filesystem write monitor: writes that restore
// every recorded attribute before the final snapshot remain unobservable.
func runtimeHomeManifest(t *testing.T, home string) runtimeManifest {
	t.Helper()
	root := filepath.Join(home, ".weft")
	result := runtimeManifest{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		value := runtimeManifestEntry{Mode: info.Mode(), Modified: info.ModTime().UnixNano()}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			value.Target, err = os.Readlink(path)
		case info.Mode().IsRegular():
			value.Bytes, err = os.ReadFile(path) // #nosec G122 -- read-only manifest of a test-owned sentinel HOME; WalkDir and Lstat exclude symlink contents.
		}
		if err != nil {
			return err
		}
		result[filepath.ToSlash(rel)] = value
		return nil
	})
	if err != nil {
		t.Fatalf("sentinel manifest prerequisite: %v", err)
	}
	if len(result) == 0 {
		t.Fatal("empty sentinel manifest would be vacuous")
	}
	return result
}
func runtimeManifestsEqual(a, b runtimeManifest) bool { return reflect.DeepEqual(a, b) }
func assertRuntimeManifestEqual(t *testing.T, before, after runtimeManifest) {
	t.Helper()
	if !runtimeManifestsEqual(before, after) {
		t.Fatalf("sentinel HOME/.weft changed:\nbefore=%#v\nafter=%#v", before, after)
	}
}
func seedRuntimeSentinel(t *testing.T, home string) {
	t.Helper()
	root := filepath.Join(home, ".weft")
	if err := os.MkdirAll(filepath.Join(root, "existing"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sentinel"), []byte("sentinel bytes\x00\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "existing", "nested"), []byte("nested bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sentinel", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink == 0 {
			paths = append(paths, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Child-first timestamps avoid making a directory freshly modified by setup.
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, path := range paths {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
}
