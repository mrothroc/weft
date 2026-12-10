package sqlite

import (
	"errors"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// IsRetryableBusy reports contention that may be retried in a new transaction.
func IsRetryableBusy(err error) bool {
	var cause *sqlite.Error
	return errors.As(err, &cause) && cause != nil && (cause.Code() == sqlite3.SQLITE_BUSY || cause.Code() == sqlite3.SQLITE_BUSY_SNAPSHOT)
}

// isFKConstraintError reports whether err is a SQLite foreign key constraint violation.
func isFKConstraintError(err error) bool {
	return isSQLiteError(err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY)
}

// isUniqueConstraintError reports whether err is a SQLite unique constraint violation.
func isUniqueConstraintError(err error) bool {
	return isSQLiteError(err, sqlite3.SQLITE_CONSTRAINT_UNIQUE)
}

// isNoSuchTableError reports whether err is a SQLite "no such table" error.
// SQLite reports a missing table as a generic SQLITE_ERROR with the canonical
// message "no such table: <name>"; there is no dedicated extended code, so we
// match the stable message text.
func isNoSuchTableError(err error) bool {
	return isSQLiteError(err, sqlite3.SQLITE_ERROR) && strings.Contains(err.Error(), "no such table")
}

// isSQLiteError reports whether err is a SQLite error with the given extended result code.
func isSQLiteError(err error, code int) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == code
}
