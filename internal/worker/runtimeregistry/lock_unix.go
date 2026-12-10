//go:build unix

package runtimeregistry

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// lock acquires an exclusive advisory lock over the whole registry base dir via
// flock(2) on a shared ".lock" file. The atomic temp+rename in atomicWrite
// prevents torn files; this lock additionally serializes concurrent
// Write/Remove across processes so they never race on the directory (List takes
// the shared, non-creating readLock instead). The
// returned func releases the lock and closes the descriptor; callers defer it.
func (r *Registry) lock() (func(), error) {
	if err := r.validate(true); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(r.baseDir, baseDirPerm); err != nil {
		return nil, fmt.Errorf("runtimeregistry: create base dir: %w", err)
	}
	lockPath := filepath.Join(r.baseDir, lockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, entryFilePerm)
	if err != nil {
		return nil, fmt.Errorf("runtimeregistry: open lock file: %w", err)
	}
	// os.File.Fd() returns a uintptr; on darwin/linux a file descriptor is
	// always a small non-negative int, so this conversion cannot overflow.
	fd := int(f.Fd()) //nolint:gosec // G115: a unix fd from os.File.Fd() always fits in int
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("runtimeregistry: acquire lock: %w", err)
	}
	return func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = f.Close()
	}, nil
}

// readLock takes a SHARED lock for a read without creating anything: a read
// must never write, and HOME can point at a project checkout (e2e, isolated
// runs), where a created base dir or lock file dirties the tree. A missing lock
// file means no writer has run yet, so there is nothing to serialize against;
// atomicWrite's temp+rename already keeps a concurrent first write untorn.
func (r *Registry) readLock() (func(), error) {
	f, err := os.Open(filepath.Join(r.baseDir, lockFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return func() {}, nil
		}
		return nil, fmt.Errorf("runtimeregistry: open lock file: %w", err)
	}
	fd := int(f.Fd()) //nolint:gosec // G115: a unix fd from os.File.Fd() always fits in int
	if err := unix.Flock(fd, unix.LOCK_SH); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("runtimeregistry: acquire read lock: %w", err)
	}
	return func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = f.Close()
	}, nil
}
