//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storepaths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectStoreGuardRefusesReplacementInode(t *testing.T) {
	state := filepath.Join(t.TempDir(), DirName)
	guard, err := LockProjectStore(state, true, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = guard.Close() })
	if err := guard.Verify(); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(state, projectStoreLock)
	if err := os.Rename(lock, filepath.Join(state, "original-lock")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := guard.Verify(); err == nil {
		t.Fatal("guard accepted a replacement lock inode")
	}
}
