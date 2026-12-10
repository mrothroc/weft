package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func rollbackTestPool(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;
		CREATE TABLE parent (id INTEGER PRIMARY KEY);
		CREATE TABLE child (id INTEGER PRIMARY KEY REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED);
		INSERT INTO parent VALUES (1);`); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func rollbackTestDriverConnection(t *testing.T, db *sql.DB) any {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var identity any
	if err = conn.Raw(func(value any) error { identity = value; return nil }); err != nil {
		t.Fatal(err)
	}
	return identity
}

func TestFailedIssuerWriteDiscardsConnectionWhenRollbackFails(t *testing.T) {
	for _, site := range []string{"writer", "genesis", "transition", "witness"} {
		t.Run(site, func(t *testing.T) {
			db, path := rollbackTestPool(t)
			ctx := t.Context()
			dir := filepath.Join(t.TempDir(), "issuer")
			var witness *Continuity
			if site == "transition" {
				var err error
				witness, err = OpenContinuity(ctx, db, dir, "issuer", path)
				if err != nil {
					t.Fatal(err)
				}
			}
			before := rollbackTestDriverConnection(t, db)
			failedWrite := errors.New("stop after opening transaction")
			breakRollback := func(conn *sql.Conn) error {
				t.Helper()
				// COMMIT is six bytes. SQLite cannot prepare the eight-byte
				// ROLLBACK, so the transaction survives until driver close.
				if _, err := sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_SQL_LENGTH, 7); err != nil {
					t.Fatal(err)
				}
				return failedWrite
			}

			var err error
			switch site {
			case "writer":
				err = (&Store{db: db}).write(ctx, func(conn *sql.Conn) error {
					if _, err := conn.ExecContext(ctx, "INSERT INTO child VALUES (2)"); err != nil {
						t.Fatal(err)
					}
					_ = breakRollback(conn) // The sentinel is for commit hooks; this path fails at COMMIT instead.
					return nil              // The deferred foreign key fails at COMMIT.
				})
			case "genesis":
				_, err = openContinuity(ctx, db, dir, "issuer", path, &continuityEnrollment{Commit: breakRollback})
			case "transition":
				err = witness.Write(ctx, "cleanup_test", breakRollback)
			case "witness":
				conn, checkoutErr := db.Conn(ctx)
				if checkoutErr != nil {
					t.Fatal(checkoutErr)
				}
				borrowed := context.WithValue(ctx, sourceConnectionKey{}, sourceWriter{db: db, conn: conn})
				err = sourceWitnessRecovery(borrowed, db, func() error { return breakRollback(conn) })
				_ = conn.Close()
			}

			var native *sqlite.Error
			if site == "writer" {
				if !errors.As(err, &native) || native.Code() != sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
					t.Fatalf("expected failed COMMIT with deferred foreign key, got %v", err)
				}
			} else if !errors.Is(err, failedWrite) {
				t.Fatalf("%s did not reach its transaction callback: %v", site, err)
			}
			if rollbackTestDriverConnection(t, db) == before {
				t.Fatal("connection whose ROLLBACK failed returned to the pool")
			}
			if !strings.Contains(err.Error(), "(18)") {
				t.Fatalf("missing SQLITE_TOOBIG rollback cause: %v", err)
			}
			if _, err := db.Exec("INSERT INTO child VALUES (1)"); err != nil {
				t.Fatalf("replacement cannot write: %v", err)
			}
			var count int
			if err := db.QueryRow("SELECT count(*) FROM child WHERE id = 2").Scan(&count); err != nil || count != 0 {
				t.Fatalf("failed transaction persisted: count=%d error=%v", count, err)
			}
		})
	}
}

func TestIssuerRollbackKeepsCleanConnection(t *testing.T) {
	for _, name := range []string{"caller-cancelled", "already-rolled-back"} {
		t.Run(name, func(t *testing.T) {
			db, _ := rollbackTestPool(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			before := rollbackTestDriverConnection(t, db)
			primary := errors.New("cancelled operation")
			err := (&Store{db: db}).write(ctx, func(conn *sql.Conn) error {
				if name == "already-rolled-back" {
					_, err := conn.ExecContext(ctx, "INSERT OR ROLLBACK INTO parent VALUES (1)")
					primary = err
					return err
				}
				if _, err := conn.ExecContext(ctx, "INSERT INTO child VALUES (1)"); err != nil {
					t.Fatal(err)
				}
				cancel()
				return primary
			})
			if primary == nil || err == nil || !errors.Is(err, primary) || err.Error() != primary.Error() {
				t.Fatalf("clean rollback should preserve just the primary error: %v (primary: %v)", err, primary)
			}
			if rollbackTestDriverConnection(t, db) != before {
				t.Fatal("clean connection was discarded")
			}
			if _, err := db.Exec("INSERT INTO child VALUES (1)"); err != nil {
				t.Fatalf("clean connection cannot write after rollback: %v", err)
			}
		})
	}
}
