//go:build unix

package ownedtemp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// ownerLockSupported reports that Create marks ownership with a held flock.
const ownerLockSupported = true

const (
	maxCreateAttempts = 10
	ownerNameSpace    = 10_000_000_000
)

// held keeps every live owner descriptor and its root referenced so the
// garbage collector cannot close them before release runs.
var (
	heldMu sync.Mutex
	held   = map[*os.File]*os.Root{}
)

func create(prefix string) (string, func() error, error) {
	base := os.TempDir()
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", nil, fmt.Errorf("ownedtemp: open temp root: %w", err)
	}
	sweep(root, prefix)
	for attempt := 0; attempt < maxCreateAttempts; attempt++ {
		name, err := randomOwnerName(prefix)
		if err != nil {
			_ = root.Close()
			return "", nil, err
		}
		owner, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			_ = root.Close()
			return "", nil, fmt.Errorf("ownedtemp: create owner file: %w", err)
		}
		if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			removeIfSame(root, owner, name)
			_ = owner.Close()
			continue
		}
		descriptor, err := owner.Stat()
		if err != nil {
			_ = owner.Close()
			continue
		}
		onDisk, err := root.Stat(name)
		if err != nil || !os.SameFile(descriptor, onDisk) {
			_ = owner.Close()
			continue
		}
		dirName := strings.TrimSuffix(name, ownerSuffix)
		if err := root.Mkdir(dirName, 0700); err != nil {
			// Remove the owned name while its lock is still held.
			_ = root.Remove(name)
			_ = owner.Close()
			if errors.Is(err, os.ErrExist) {
				continue
			}
			_ = root.Close()
			return "", nil, fmt.Errorf("ownedtemp: create directory: %w", err)
		}
		hold(root, owner)
		return filepath.Join(base, dirName), func() error {
			return release(root, dirName, name, owner)
		}, nil
	}
	_ = root.Close()
	return "", nil, fmt.Errorf("ownedtemp: exhausted %d attempts for prefix %q", maxCreateAttempts, prefix)
}

func randomOwnerName(prefix string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("ownedtemp: random owner name: %w", err)
	}
	digits := binary.BigEndian.Uint64(raw[:]) % ownerNameSpace
	return fmt.Sprintf("%s%010d%s", prefix, digits, ownerSuffix), nil
}

// sweep removes dead owners' directories so their disk is reclaimed. It is
// best effort and never reports an error.
func sweep(root *os.Root, prefix string) {
	entries, err := readRootDir(root, ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ownerSuffix) {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		file, err := root.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			_ = file.Close()
			continue
		}
		descriptor, err := file.Stat()
		if err != nil {
			_ = file.Close()
			continue
		}
		onDisk, err := root.Stat(name)
		if err != nil || !os.SameFile(descriptor, onDisk) {
			_ = file.Close()
			continue
		}
		dirName := strings.TrimSuffix(name, ownerSuffix)
		if err := removeTree(root, dirName); err != nil {
			_ = file.Close()
			continue
		}
		_ = root.Remove(name)
		_ = file.Close()
	}
}

func release(root *os.Root, dirName, ownerName string, file *os.File) error {
	// A directory that could not be removed keeps its owner file, so a later
	// sweep still recognises it once this process's lock is gone.
	err := removeTree(root, dirName)
	if err == nil {
		if ownerErr := root.Remove(ownerName); ownerErr != nil && !os.IsNotExist(ownerErr) {
			err = ownerErr
		}
	}
	_ = file.Close()
	drop(file)
	_ = root.Close()
	return err
}

// removeIfSame removes name only when it still names the open descriptor, so a
// retry never deletes a name another create has since placed at the same path.
func removeIfSame(root *os.Root, file *os.File, name string) {
	descriptor, err := file.Stat()
	if err != nil {
		return
	}
	onDisk, err := root.Stat(name)
	if err != nil || !os.SameFile(descriptor, onDisk) {
		return
	}
	_ = root.Remove(name)
}

func readRootDir(root *os.Root, name string) ([]os.DirEntry, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.ReadDir(-1)
}

func hold(root *os.Root, file *os.File) {
	heldMu.Lock()
	held[file] = root
	heldMu.Unlock()
}

func drop(file *os.File) {
	heldMu.Lock()
	delete(held, file)
	heldMu.Unlock()
}
