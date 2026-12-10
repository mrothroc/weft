//go:build unix

package adhoclease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(stat.Uid) == int64(os.Geteuid())
}
func privateDirectory(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || !owned(info) {
		return nil, errors.New("effect root must be a real owner-only directory")
	}
	return info, nil
}
func (s *Store) gatePath(runID string) string {
	sum := sha256.Sum256([]byte(s.authorityID + "\x00" + runID))
	return filepath.Join(s.lockRoot, hex.EncodeToString(sum[:])+".lock")
}
func (s *Store) withGate(ctx context.Context, runID string, create bool, fn func() error) (err error) {
	if s.continuity != nil {
		if err := checkedContinuity(borrowedContinuityContext(ctx, s), s.continuity); err != nil {
			return err
		}
	}
	if runID == "" {
		return ErrConflict
	}
	info, err := privateDirectory(s.lockRoot)
	if err != nil {
		return err
	}
	if !os.SameFile(info, s.rootIdentity) {
		return errors.New("effect root identity changed")
	}
	path := s.gatePath(runID)
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC
	var fd int
	created := false
	if create {
		fd, err = unix.Open(path, flags|unix.O_CREAT|unix.O_EXCL, 0600)
		if errors.Is(err, unix.EEXIST) {
			fd, err = unix.Open(path, flags, 0600)
		} else if err == nil {
			created = true
		}
	} else {
		fd, err = unix.Open(path, flags, 0600)
	}
	if err != nil {
		return err
	}
	if fd < 0 {
		return errors.New("invalid native lock descriptor")
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { err = errors.Join(err, file.Close()) }()
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 || !owned(stat) {
		return errors.New("effect lock must be an owner-only regular file")
	}
	// A retained hard-link anchor detects lock-name deletion/replacement across
	// independently opened stores. Neither name is ever removed by this package.
	anchor := path + ".anchor"
	anchorCreated := false
	if create {
		if e := os.Link(path, anchor); e != nil {
			if !errors.Is(e, os.ErrExist) {
				return e
			}
		} else {
			anchorCreated = true
		}
	}
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if err != unix.EWOULDBLOCK && err != unix.EAGAIN {
			return err
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	defer func() { err = errors.Join(err, unix.Flock(fd, unix.LOCK_UN)) }()
	checkNames := func() error {
		for _, name := range []string{path, anchor} {
			present, e := os.Lstat(name)
			if e != nil {
				return e
			}
			if !present.Mode().IsRegular() || !os.SameFile(stat, present) {
				return errors.New("effect lock inode changed")
			}
		}
		return nil
	}
	if err := checkNames(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// Publish only after physical creation, flock, and the existing same-inode
	// checks. A crash or failed registration leaves an unregistered, checked pair.
	// Split creators cannot prove ownership of both names and remain unregistered.
	if created && anchorCreated {
		if err := runtimepath.RegisterEffectLockOwner(ctx, s.layout, path, file); err != nil {
			return err
		}
		if err := checkNames(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return fn()
}
