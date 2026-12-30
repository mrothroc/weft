// Package inboxschema checks compatibility before any daemon store changes the shared file.
package inboxschema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// LegacyEscalationSchemaError identifies a physical table requiring offline migration.
type LegacyEscalationSchemaError struct{ Table string }

func (e *LegacyEscalationSchemaError) Error() string {
	return fmt.Sprintf("daemon.db contains table %s. This store predates v0.10.0. Stop all writers, back up daemon.db and hand-migrate the legacy tables offline following docs/maintainer-guide.md#hand-migrating-legacy-escalation-tables.", e.Table)
}

// CheckCatalog also runs under the caller's writer reservation. Previous releases
// installed diagnostic views at these names, which contain no history.
func CheckCatalog(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var table string
	err := q.QueryRowContext(ctx, `SELECT name FROM main.sqlite_master
 WHERE type='table' AND name COLLATE NOCASE IN ('escalations','_escalation_meta')
 ORDER BY name COLLATE NOCASE DESC LIMIT 1`).Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &LegacyEscalationSchemaError{Table: table}
}

// ProbeDSN accepts the native path or SQLite file URI used by the opener.
// Only the filename is carried over so caller pragmas cannot mutate the file.
func ProbeDSN(ctx context.Context, dsn string, busyMillis int) error {
	if strings.HasPrefix(dsn, "file:") {
		u, err := url.Parse(dsn)
		if err != nil {
			return err
		}
		if u.Query().Get("mode") == "memory" {
			return nil
		}
		dsn = u.Path
		if u.Opaque != "" {
			dsn, err = url.PathUnescape(u.Opaque)
			if err != nil {
				return err
			}
		}
	}
	if dsn == ":memory:" || dsn == "" {
		return nil
	}
	return Probe(ctx, dsn, busyMillis)
}

// Probe reads committed WAL data without allowing recovery, a journal-mode
// switch or a checkpoint on close. Creation policy stays with the real opener.
func Probe(ctx context.Context, path string, busyMillis int) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(absolute, "mode=ro&_pragma=busy_timeout("+strconv.Itoa(busyMillis)+")"))
	if err != nil {
		return err
	}
	err = CheckCatalog(ctx, db)
	return errors.Join(err, db.Close())
}

// CloseRejected closes an opener's private pool after its connection has
// returned. On legacy refusal, keep a native read-only attachment through
// writable close so SQLite cannot checkpoint committed history into main.
// Cleanup runs even if the request was canceled after reading the catalog.
func CloseRejected(db *sql.DB, cause error) (err error) {
	var legacy *LegacyEscalationSchemaError
	if !errors.As(cause, &legacy) {
		return errors.Join(cause, db.Close())
	}
	var path string
	if err = db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil || path == "" {
		return errors.Join(cause, err, db.Close())
	}
	reader, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro"))
	if err != nil {
		return errors.Join(cause, err, db.Close())
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	tx, err := reader.Begin()
	if err != nil {
		return errors.Join(cause, err, db.Close())
	}
	defer func() { err = errors.Join(err, tx.Rollback()) }()
	var version int
	err = tx.QueryRow("PRAGMA main.schema_version").Scan(&version)
	return errors.Join(cause, err, db.Close())
}
