//go:build unix

package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLeaseRootDirectorySweepSafety(t *testing.T) {
	parent := t.TempDir()
	owner, err := newLeaseRootControlDirectory(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	path := owner.Name()
	assertPresent := func(path, reason string) {
		t.Helper()
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("sweep removed %s: %v", reason, err)
		}
	}
	sweepLeaseRootDirectories(parent, os.Getuid())
	assertPresent(path, "live locked incarnation")
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate another uid scanning this uid's abandoned directory. Actual uid
	// admission is read from the opened inode, never a name or caller payload.
	sweepLeaseRootDirectories(parent, os.Getuid()+1)
	assertPresent(path, "another uid's incarnation")
	sweepLeaseRootDirectories(parent, os.Getuid())
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("dead directory retained: %v", err)
	}

	for _, kind := range []string{"legacy", "unknown_contents", "symlink", "shared_mode"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(parent, leaseRootDirectoryPrefix+kind)
			if kind == "legacy" {
				path = filepath.Join(parent, "weft-root-legacy")
			}
			if kind == "symlink" {
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if kind == "unknown_contents" {
					if err := os.WriteFile(filepath.Join(path, "unrelated"), []byte("keep"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "shared_mode" {
					if err := os.Chmod(path, 0755); err != nil {
						t.Fatal(err)
					}
				}
			}
			sweepLeaseRootDirectories(parent, os.Getuid())
			assertPresent(path, kind)
		})
	}
}
