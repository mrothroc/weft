//go:build unix

package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func openContinuityFile(path string, create bool) (*os.File, error) {
	f, _, err := openContinuityDescriptor(path, create)
	return f, err
}

func openContinuityDescriptor(path string, create bool) (*os.File, int, error) {
	return openContinuityAccess(path, create, true)
}

func readContinuityFile(path string) (*os.File, error) {
	f, _, err := openContinuityAccess(path, false, false)
	return f, err
}

func openContinuityAccess(path string, create, writable bool) (*os.File, int, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if writable {
		flags = unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Open(path, flags, 0600)
	if err != nil {
		return nil, 0, err
	}
	if fd < 0 {
		return nil, 0, errors.New("invalid native lock descriptor")
	}
	f := os.NewFile(uintptr(fd), path)
	i, err := f.Stat()
	if err != nil || !i.Mode().IsRegular() || i.Mode().Perm() != 0600 || !owned(i) {
		return nil, 0, errors.Join(continuityFailure(), f.Close())
	}
	return f, fd, nil
}
func lockContinuity(ctx context.Context, directory string) (func(), error) {
	return lockContinuityMode(ctx, directory, true)
}

func lockExistingContinuity(ctx context.Context, directory string) (func(), error) {
	return lockContinuityMode(ctx, directory, false)
}

func lockContinuityMode(ctx context.Context, directory string, create bool) (func(), error) {
	path := filepath.Join(directory, "continuity.lock")
	var f *os.File
	var fd int
	var err error
	createFiles := func() error {
		f, fd, err = openContinuityDescriptor(path, create)
		if err != nil {
			return err
		}
		if create {
			if err = os.Link(path, path+".anchor"); err != nil && !os.IsExist(err) {
				return errors.Join(err, f.Close())
			}
		}
		return nil
	}
	// Existing files require no source effect. Do not take the database writer
	// before waiting on their continuity lock: M0 may already hold that writer.
	existing := false
	if create {
		f, fd, err = openContinuityDescriptor(path, false)
		if err == nil {
			_, anchorErr := os.Lstat(path + ".anchor")
			if anchorErr == nil {
				existing = true
			} else {
				closeErr := f.Close()
				err = errors.Join(anchorErr, closeErr)
				f = nil
				if errors.Is(anchorErr, os.ErrNotExist) {
					err = closeErr
				}
			}
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	if err == nil && !existing {
		if db, _ := ctx.Value(sourceFilesystemDBKey{}).(*sql.DB); create && db != nil {
			err = sourceFilesystemEffect(ctx, db, createFiles)
		} else {
			err = createFiles()
		}
	}
	if err != nil {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
		return nil, err
	}
	anchor := path + ".anchor"
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if err != unix.EWOULDBLOCK && err != unix.EAGAIN {
			return nil, errors.Join(err, f.Close())
		}
		if observe, ok := ctx.Value(continuityWaitObserverKey{}).(func()); ok {
			observe()
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, errors.Join(ctx.Err(), f.Close())
		case <-timer.C:
		}
	}
	info, err := f.Stat()
	for _, name := range []string{path, anchor} {
		i, e := os.Lstat(name)
		if err != nil || e != nil || !i.Mode().IsRegular() || !os.SameFile(info, i) {
			_ = unix.Flock(fd, unix.LOCK_UN)
			return nil, errors.Join(continuityFailure(), f.Close())
		}
	}
	return func() { _ = unix.Flock(fd, unix.LOCK_UN); _ = f.Close() }, nil
}

func maintenanceDirectoryIdentity(info os.FileInfo) (string, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ErrUnavailable
	}
	return fmt.Sprintf("directory:%x:%x", stat.Dev, stat.Ino), nil
}
