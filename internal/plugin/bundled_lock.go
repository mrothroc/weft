package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/internal/pathutil"
)

const (
	bundledLockSuffix      = ".lock"
	bundledLockWaitTimeout = 5 * time.Second
	bundledLockMinBackoff  = 10 * time.Millisecond
	bundledLockMaxBackoff  = 100 * time.Millisecond
)

func bundledLockPath(root, name string) string {
	return filepath.Join(root, name+bundledLockSuffix)
}

func openBundledLock(lockPath string) (*os.File, error) {
	parent, name := filepath.Dir(lockPath), filepath.Base(lockPath)
	// Runtime descendant validation expects a directory. The leaf is a file
	// verified separately relative to the opened cache directory.
	if err := validateBundledRuntimeDestination(parent); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, fmt.Errorf("creating bundled plugin lock parent: %w", err)
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, fmt.Errorf("opening bundled plugin lock parent: %w", err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("bundled plugin lock %q must be a regular file", lockPath)
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("checking bundled plugin lock %q: %w", lockPath, err)
	}
	file, err := pathutil.OpenOrCreateRootFile(root, name, os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening bundled plugin lock %q: %w", lockPath, err)
	}
	info, err = file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("checking opened bundled plugin lock %q: %w", lockPath, err)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("bundled plugin lock %q must be a regular file", lockPath)
	}
	return file, nil
}

// TryExclusiveFileLock holds the lock until the caller closes file.
func TryExclusiveFileLock(file *os.File) (bool, error) {
	return tryBundledFileLock(file)
}

func acquireBundledLock(lockPath string) (*os.File, error) {
	return lockBundledFile(lockPath, bundledLockWaitTimeout)
}

// TryWithBundledCacheLock runs a cache deletion under the materializer's lock.
// A busy lock returns false with no error and leaves the effect uncalled.
func TryWithBundledCacheLock(root, name string, effect func() error) (held bool, err error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." || strings.HasSuffix(name, bundledLockSuffix) {
		return false, fmt.Errorf("invalid bundled plugin cache name %q", name)
	}
	lock, err := lockBundledFile(bundledLockPath(root, name), 0)
	if err != nil || lock == nil {
		return false, err
	}
	defer func() { err = errors.Join(err, releaseBundledLock(lock)) }()
	return true, effect()
}

// A zero wait makes one attempt and returns (nil, nil) on contention.
func lockBundledFile(lockPath string, wait time.Duration) (locked *os.File, err error) {
	file, err := openBundledLock(lockPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		if locked == nil {
			_ = file.Close()
		}
	}()

	deadline := time.Now().Add(wait)
	backoff := bundledLockMinBackoff
	for {
		held, err := tryBundledFileLock(file)
		if err != nil {
			return nil, fmt.Errorf("locking bundled plugin lock %q: %w", lockPath, err)
		}
		if held {
			return file, nil
		}
		if wait == 0 {
			return nil, nil
		}
		if remaining := time.Until(deadline); remaining > 0 {
			time.Sleep(min(backoff, remaining))
			backoff = min(backoff*2, bundledLockMaxBackoff)
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("timed out acquiring bundled plugin lock %q", lockPath)
		}
	}
}

func releaseBundledLock(lock *os.File) error {
	// Closing releases ownership. The pathname must keep naming the same inode.
	return lock.Close()
}
