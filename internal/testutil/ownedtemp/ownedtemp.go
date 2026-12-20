// Package ownedtemp creates private temporary directories whose ownership is
// held by a file lock, so the kernel releases them when the owning process
// dies without running deferred cleanup.
package ownedtemp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ownerSuffix names the sibling file that carries the directory's ownership lock.
const ownerSuffix = ".owner"

// Create makes a private directory named <prefix><random> in os.TempDir(),
// owned by this process, and first removes same-prefix directories whose
// owning process is gone. release removes the directory and its owner file.
func Create(prefix string) (dir string, release func() error, err error) {
	if err := validatePrefix(prefix); err != nil {
		return "", nil, err
	}
	return create(prefix)
}

func validatePrefix(prefix string) error {
	if prefix == "" {
		return fmt.Errorf("ownedtemp: prefix must not be empty")
	}
	if strings.ContainsAny(prefix, `/\`) || strings.ContainsRune(prefix, os.PathSeparator) {
		return fmt.Errorf("ownedtemp: prefix %q contains a path separator", prefix)
	}
	if !strings.HasSuffix(prefix, "-") {
		return fmt.Errorf("ownedtemp: prefix %q must end with %q", prefix, "-")
	}
	return nil
}

// removeTree removes name beneath root. A symlink is removed as a link; if
// removal fails, real directories in the tree are made owner-writable and
// removal is retried.
func removeTree(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return root.Remove(name)
	}
	if err := root.RemoveAll(name); err == nil {
		return nil
	}
	makeOwnerWritable(root, name)
	return root.RemoveAll(name)
}

// makeOwnerWritable adds owner rwx to every real directory in the tree, never
// following a symlink and never escaping root.
func makeOwnerWritable(root *os.Root, name string) {
	info, err := root.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	if info.Mode().Perm()&0700 != 0700 {
		_ = root.Chmod(name, info.Mode().Perm()|0700)
	}
	dir, err := root.Open(name)
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return
	}
	for _, entry := range entries {
		makeOwnerWritable(root, filepath.Join(name, entry.Name()))
	}
}
