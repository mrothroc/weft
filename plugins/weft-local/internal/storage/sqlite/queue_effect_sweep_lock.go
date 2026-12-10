package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"wefthq.dev/weft/internal/pathutil"
)

// Reconciliation stripes bound sidecar files per store. A collision only
// defers work. Closing the descriptor releases ownership even on process exit.
func (l *SQLiteTaskLeaser) tryEffectSweepLock(ctx context.Context, row string) (func(), error) {
	var path string
	if err := l.db.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		return nil, err
	}
	if path == "" {
		return tryInMemoryEffectSweepLock(l.db, row), nil
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	stripe := sha256.Sum256([]byte(filepath.Base(path) + "\x00" + row))
	file, err := pathutil.OpenOrCreateRootFile(root, fmt.Sprintf("effect-sweep-%02x.lock", stripe[0]), os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	locked, err := tryEffectSweepFileLock(file)
	if err != nil || !locked {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

var memoryEffectSweeps sync.Map

func tryInMemoryEffectSweepLock(db *sql.DB, row string) func() {
	key := struct {
		db  *sql.DB
		row string
	}{db, row}
	if _, loaded := memoryEffectSweeps.LoadOrStore(key, struct{}{}); loaded {
		return nil
	}
	return func() { memoryEffectSweeps.Delete(key) }
}
