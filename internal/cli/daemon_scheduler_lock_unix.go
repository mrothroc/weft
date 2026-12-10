//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
)

func openSchedulerLockFile(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("opening scheduler lock %s: %w", path, err)
	}
	if fd < 0 {
		return nil, errors.New("negative scheduler lock descriptor")
	}
	file := os.NewFile(uintptr(fd), path)
	if err = validateSchedulerLockFile(file, path); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}
func validateSchedulerLockFile(file *os.File, path string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || int64(stat.Uid) != int64(os.Getuid()) || stat.Nlink != 1 {
		return fmt.Errorf("unsafe scheduler lock file %s", path)
	}
	named, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if named.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, named) {
		return fmt.Errorf("scheduler lock pathname replaced: %s", path)
	}
	return nil
}
func trySchedulerFileLock(file *os.File) error {
	err := schedulerFileFlock(file, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return errSchedulerLockBusy
	}
	return err
}
func unlockSchedulerFile(file *os.File) error { return schedulerFileFlock(file, syscall.LOCK_UN) }
func schedulerFileFlock(file *os.File, operation int) error {
	fd := file.Fd()
	if fd > math.MaxInt {
		return errors.New("invalid scheduler lock descriptor")
	}
	return syscall.Flock(int(fd), operation)
}
