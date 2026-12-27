package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

// EnableWAL explicitly converts an existing shared daemon journal. The caller
// enrolls the command in maintenance and supplies a bounded context.
func (s *Store) EnableWAL(ctx context.Context) (mode string, err error) {
	if err = s.validateAdhocJournal(); err != nil {
		return "", err
	}
	identity, err := os.Lstat(s.path)
	if err != nil {
		return "", err
	}
	if err = inboxschema.Probe(ctx, s.path, 0); err != nil {
		return "", contended(err)
	}
	release, err := retainWALReader(ctx, s.path)
	if err != nil {
		return "", contended(err)
	}
	if release != nil {
		defer func() { err = errors.Join(err, release()) }()
	}
	db, err := sql.Open("sqlite", sqliteuri.File(s.path, "mode=rw&_pragma=busy_timeout(0)"))
	if err != nil {
		return "", err
	}
	db.SetMaxOpenConns(1)
	defer func() { err = errors.Join(err, db.Close()) }()
	err = sqliteguard.WithSourceWAL(ctx, db, func(ctx context.Context, conn *sql.Conn) error {
		if err := s.checkAdhocIdentity(identity); err != nil {
			return err
		}
		return escalation.CheckMaintenanceWriter(sqliteguard.OwnerReadContext(ctx), conn)
	})
	if err != nil {
		return "", contended(err)
	}
	if err = db.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&mode); err != nil {
		return "", contended(err)
	}
	if err = s.checkAdhocIdentity(identity); err != nil {
		return "", err
	}
	if mode != "wal" {
		return "", &adhoclease.JournalModeError{Observed: mode}
	}
	return mode, nil
}

// retainWALReader prevents the writable connection's final close from
// checkpointing an existing WAL. A rollback-journal reader must be released
// before conversion so it cannot block the exclusive reservation.
func retainWALReader(ctx context.Context, path string) (func() error, error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=busy_timeout(0)"))
	if err != nil {
		return nil, err
	}
	// Hold the read lock until the writable handle closes, even on cancellation.
	tx, err := db.BeginTx(context.WithoutCancel(ctx), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	closeReader := func() error { return errors.Join(tx.Rollback(), db.Close()) }
	var mode string
	if err = tx.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&mode); err != nil || mode != "wal" {
		return nil, errors.Join(err, closeReader())
	}
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA main.schema_version").Scan(&version); err != nil {
		return nil, errors.Join(err, closeReader())
	}
	return closeReader, nil
}
