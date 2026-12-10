//go:build darwin || linux

package main

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

type stampState int

const (
	stampAbsent stampState = iota
	stampValid
	stampMalformed
)

func ownedByUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

// openSafe opens a namespace file without following symlinks and refuses anything
// but a private regular file owned by this user (protocol rule R1).
func openSafe(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	if fd < 0 {
		return nil, errors.New("negative opened slot descriptor")
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !ownedByUser(info)) {
		err = errors.New("unsafe CPU slot file")
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func openNamespaceFile(path string) (*os.File, error) {
	return openSafe(path, syscall.O_CREAT|syscall.O_RDWR)
}

// readStamp reads the slot stamp; an absent stamp is a legacy namespace.
func readStamp(root string) (int, stampState, error) {
	file, err := openSafe(filepath.Join(root, stampFile), syscall.O_RDONLY)
	if errors.Is(err, syscall.ENOENT) {
		return legacySlots, stampAbsent, nil
	}
	if err != nil {
		return 0, stampMalformed, err
	}
	data, err := io.ReadAll(io.LimitReader(file, 64))
	if err = errors.Join(err, file.Close()); err != nil {
		return 0, stampMalformed, err
	}
	if slots, ok := parseStamp(data); ok {
		return slots, stampValid, nil
	}
	return 0, stampMalformed, nil
}

// writeStamp replaces the stamp atomically through a private temporary file.
func writeStamp(root, content string) error {
	tmp := filepath.Join(root, stampFile+".tmp")
	file, err := openSafe(tmp, syscall.O_CREAT|syscall.O_TRUNC|syscall.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, content)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, stampFile)) // #nosec G703 -- both paths are inside the validated UID namespace.
}

func descriptor(file *os.File) (int, error) {
	fd := file.Fd()
	if fd > math.MaxInt {
		return 0, errors.New("invalid slot descriptor")
	}
	return int(fd), nil
}

func tryLock(file *os.File) (bool, error) {
	fd, err := descriptor(file)
	if err != nil {
		return false, err
	}
	err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}

func unlock(file *os.File) error {
	fd, err := descriptor(file)
	if err != nil {
		return err
	}
	return syscall.Flock(fd, syscall.LOCK_UN)
}

// waitLock blocks in the kernel until this descriptor holds the slot. A blocked
// flock is the kernel's own queue: no polling, no timer, one wakeup on release.
func waitLock(file *os.File) error {
	fd, err := descriptor(file)
	if err != nil {
		return err
	}
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
