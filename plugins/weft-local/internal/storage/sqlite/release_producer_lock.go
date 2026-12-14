package sqlite

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/pathutil"
)

// AcquireReleaseProducerLock serializes local producers for one release across
// processes. It fails closed when the store has no on-disk path or the lock is
// held. The returned function releases the descriptor; the caller must not hold
// it while a command runs or a person considers a review.
func (s *SQLiteStore) AcquireReleaseProducerLock(ctx context.Context, releaseID string) (func(), error) {
	if strings.TrimSpace(releaseID) == "" {
		return nil, errors.New("release review producer lock requires a release ID")
	}
	var path string
	if err := s.db.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		return nil, fmt.Errorf("resolving release review lock location: %w", err)
	}
	if path == "" || path == ":memory:" {
		return nil, errors.New("release review producer lock requires an on-disk store")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("opening release review lock root: %w", err)
	}
	defer func() { _ = root.Close() }()
	stripe := sha256.Sum256([]byte(filepath.Base(path) + "\x00release-review\x00" + releaseID))
	file, err := pathutil.OpenOrCreateRootFile(root, fmt.Sprintf("release-review-%02x.lock", stripe[0]), os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	locked, err := tryReleaseProducerFileLock(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !locked {
		_ = file.Close()
		return nil, errors.New("release review producer lock is held by another process")
	}
	return func() { _ = file.Close() }, nil
}

// AcquireReleaseProducerLock fails closed inside a transaction: a file lock
// must not be held while the database writer is reserved.
func (t *txStore) AcquireReleaseProducerLock(context.Context, string) (func(), error) {
	return nil, errors.New("release review producer lock cannot be acquired inside a transaction")
}
