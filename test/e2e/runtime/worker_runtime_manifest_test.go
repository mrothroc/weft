package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSentinelHomeManifestDetectsMutations(t *testing.T) {
	for _, kind := range []string{"bytes", "mode", "type", "link-target", "same-byte-rewrite", "mtime-only", "empty-directory", "create-delete"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			seedRuntimeSentinel(t, home)
			before := runtimeHomeManifest(t, home)
			file := filepath.Join(home, ".weft", "sentinel")
			dir := filepath.Join(home, ".weft", "existing")
			link := filepath.Join(home, ".weft", "link")
			switch kind {
			case "bytes":
				if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(file, 0644); err != nil {
					t.Fatal(err)
				}
			case "type":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(file, 0700); err != nil {
					t.Fatal(err)
				}
			case "link-target":
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("existing", link); err != nil {
					t.Fatal(err)
				}
			case "same-byte-rewrite":
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, data, 0600); err != nil { // #nosec G703 -- comparator control rewrites only the sentinel file beneath this subtest's t.TempDir HOME.
					t.Fatal(err)
				}
			case "mtime-only":
				now := time.Now()
				if err := os.Chtimes(file, now, now); err != nil {
					t.Fatal(err)
				}
			case "empty-directory":
				if err := os.Mkdir(filepath.Join(dir, "new"), 0700); err != nil {
					t.Fatal(err)
				}
			case "create-delete":
				path := filepath.Join(dir, "transient")
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if runtimeManifestsEqual(before, runtimeHomeManifest(t, home)) {
				t.Fatalf("comparator missed %s positive control", kind)
			}
		})
	}
}
