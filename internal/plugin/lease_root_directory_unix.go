//go:build unix

package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Version the namespace: registries predating the lifetime lock must never be
// mistaken for dead hosts. The lock is on the directory inode, not a pathname.
const leaseRootDirectoryPrefix = "weft-root-v1-"

func newLeaseRootControlDirectory(parent string) (*os.File, error) {
	sweepLeaseRootDirectories(parent, os.Getuid())
	dir, err := os.MkdirTemp(parent, leaseRootDirectoryPrefix)
	if err != nil {
		return nil, err
	}
	f, err := openLeaseRootControlDirectory(dir, os.Getuid())
	if err == nil {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) //nolint:gosec // An OS descriptor fits in int.
	}
	if err == nil && !leaseRootDirectoryMatches(f, dir) {
		err = errors.New("lease root control directory changed during creation")
	}
	if err != nil {
		if f != nil {
			_ = f.Close()
		}
		_ = os.Remove(dir) // An initializer that lost to a sweep never serves.
		return nil, err
	}
	return f, nil
}

func openLeaseRootControlDirectory(path string, uid int) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path) //nolint:gosec // unix.Open succeeded, so fd is a nonnegative OS descriptor.
	info, err := f.Stat()
	if err == nil {
		var stat unix.Stat_t
		err = unix.Fstat(fd, &stat)
		if err == nil && (int64(stat.Uid) != int64(uid) || info.Mode().Perm()&0077 != 0) {
			err = errors.New("lease root control directory is not private to this uid")
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func leaseRootDirectoryMatches(f *os.File, path string) bool {
	opened, err := f.Stat()
	if err != nil {
		return false
	}
	current, err := os.Lstat(path)
	return err == nil && current.IsDir() && os.SameFile(opened, current)
}

func sweepLeaseRootDirectories(parent string, uid int) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	} // Uncertain ownership/liveness is retained.
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), leaseRootDirectoryPrefix) {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		f, err := openLeaseRootControlDirectory(path, uid)
		if err != nil {
			continue
		}
		// LOCK_NB cannot steal a live host's lock; death releases it in-kernel.
		if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil && leaseRootDirectoryMatches(f, path) { //nolint:gosec // An OS descriptor fits in int.
			contents, err := f.ReadDir(-1)
			known := err == nil
			for _, child := range contents {
				if child.Name() != "verify.sock" || child.Type() != os.ModeSocket {
					known = false
				}
			}
			if known {
				// Never recurse or follow a link, even inside an owned directory.
				_ = os.Remove(filepath.Join(path, "verify.sock"))
				_ = os.Remove(path)
			}
		}
		_ = f.Close()
	}
}
