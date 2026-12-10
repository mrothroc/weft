//go:build unix

package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func HoldContinuityForTest(ctx context.Context, s *Store) (func(), error) {
	return lockContinuity(ctx, s.continuity.directory)
}

// A one-shot kernel attempt, never a simulated BUSY or a production observer.
// On success the same store's real protected transition runs under that lock.
// The test archive may bridge real kernel ownership into a scoped proof;
// production proof construction remains confined to the boundary.
func TryContinuityWriteForTest(ctx context.Context, s *Store, fn func(*sql.Conn) error) (acquired bool, err error) {
	path := filepath.Join(s.continuity.directory, "continuity.lock")
	f, fd, err := openContinuityDescriptor(path, false)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, unix.Flock(fd, unix.LOCK_UN)) }()
	info, err := f.Stat()
	if err != nil {
		return true, err
	}
	anchor, err := os.Lstat(path + ".anchor")
	if err != nil || !os.SameFile(info, anchor) {
		return true, errors.Join(continuityFailure(), err)
	}
	proof := &continuityScopeProof{directory: s.continuity.directory, owner: s}
	proof.active.Store(true)
	defer proof.active.Store(false)
	ctx = context.WithValue(ctx, continuityScopeKey{}, proof)
	return true, s.write(ctx, fn)
}
