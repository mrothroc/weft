package sqliteguard

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/storepaths"
)

type snapshotDirectorySyncKey struct{}

// MigrationBackupError reports why a required pre-migration backup could not be published.
type MigrationBackupError struct {
	SourcePath    string
	SourceVersion int
	BackupPath    string
	Cause         error
}

func (e *MigrationBackupError) Error() string {
	var sqliteErr *sqlite.Error
	recovery := "check destination permissions and available space, then retry"
	if errors.Is(e.Cause, syscall.ENOSPC) || errors.Is(e.Cause, syscall.EDQUOT) ||
		(errors.As(e.Cause, &sqliteErr) && sqliteErr.Code()&0xff == sqlitelib.SQLITE_FULL) {
		recovery = "disk space exhausted; free space beside the store and retry"
	}
	return fmt.Sprintf("pre-migration backup for %q at schema v%d failed (destination %q): %v; %s",
		e.SourcePath, e.SourceVersion, e.BackupPath, e.Cause, recovery)
}

func (e *MigrationBackupError) Unwrap() error { return e.Cause }

// BackupBeforeMigration publishes a versioned sibling of an existing SQLite
// store. Its owner must keep the source reserved or quiescent through its first
// migration effect. The caller supplies the schema version observed under that
// protection.
func BackupBeforeMigration(ctx context.Context, sourcePath string, sourceVersion int) (path string, err error) {
	var target string
	defer func() {
		if err != nil {
			path = ""
			err = &MigrationBackupError{SourcePath: sourcePath, SourceVersion: sourceVersion, BackupPath: target, Cause: err}
		}
	}()
	source, err := storepaths.NormalizeStorePath(sourcePath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("backup source must be an existing regular file")
	}
	target = fmt.Sprintf("%s.pre-migration-v%d-%s-%s.backup",
		source, sourceVersion, time.Now().UTC().Format("20060102T150405Z"), rand.Text())
	checked, err := storepaths.RefuseProtectedDestination(target, []string{source, source + "-wal", source + "-shm", source + "-journal"}, nil)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, checked.Close()) }()
	if !checked.Fresh() {
		return "", storepaths.ErrProtectedDestination
	}
	db, err := sql.Open("sqlite", sqliteuri.File(source, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if err = backupSnapshotInRoot(ctx, conn, checked.Root, checked.Name, checked.VerifyPath); err != nil {
		return "", err
	}
	return checked.Path, nil
}
