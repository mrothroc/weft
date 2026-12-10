//go:build unix || windows

package plugin

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestBundledLock_ReleasePreservesFileIdentity(t *testing.T) {
	_, layout := runtimeCacheFixture(t)
	if err := runtimepath.EnsureRoot(layout); err != nil {
		t.Fatal(err)
	}
	path := bundledLockPath(layout.BundledCache(), "fixture")
	lock, err := acquireBundledLock(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	before, err := lock.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := releaseBundledLock(lock); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("release did not preserve the lock file: %v", err)
	}
	next, err := acquireBundledLock(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = releaseBundledLock(next) })
	reopened, err := next.Stat()
	if err != nil || !os.SameFile(before, reopened) {
		t.Fatalf("reacquisition changed the lock file: %v", err)
	}
}

func TestBundledLock_RejectsInvalidLeaf(t *testing.T) {
	for _, leaf := range []string{"directory", "symlink"} {
		t.Run(leaf, func(t *testing.T) {
			_, layout := runtimeCacheFixture(t)
			if err := runtimepath.EnsureRoot(layout); err != nil {
				t.Fatal(err)
			}
			root := layout.BundledCache()
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			path := bundledLockPath(root, "fixture")
			if leaf == "directory" {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				target := filepath.Join(root, "sentinel")
				if err := os.WriteFile(target, []byte("preserve"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("sentinel", path); err != nil {
					if runtime.GOOS == "windows" && os.IsPermission(err) {
						t.Skipf("symlink unavailable: %v", err)
					}
					t.Fatal(err)
				}
				t.Cleanup(func() {
					data, err := os.ReadFile(target)
					if err != nil || string(data) != "preserve" {
						t.Errorf("alias target changed: %q, %v", data, err)
					}
				})
			}
			lock, err := acquireBundledLock(path)
			if lock != nil {
				t.Cleanup(func() { _ = releaseBundledLock(lock) })
			}
			if lock != nil || err == nil || !strings.Contains(err.Error(), "must be a regular file") {
				t.Fatalf("invalid %s lock leaf admitted or misclassified: %v", leaf, err)
			}
		})
	}
}
