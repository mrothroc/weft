package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0BorrowedSourceConnectionFence(t *testing.T) {
	for _, active := range []bool{false, true} {
		name := "after-commit"
		if active {
			name = "active-writer"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if e := db.Close(); e != nil {
					t.Error(e)
				}
			}()
			db.SetMaxOpenConns(1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if e := conn.Close(); e != nil {
					t.Error(e)
				}
			}()
			run := func() (err error) {
				scoped := context.WithValue(ctx, sourceConnectionKey{}, sourceWriter{db: db, conn: conn})
				if active {
					if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
						return err
					}
					defer func() { _, e := conn.ExecContext(ctx, "ROLLBACK"); err = errors.Join(err, e) }()
					scoped = context.WithValue(ctx, sourceWriterKey{}, sourceWriter{db: db, conn: conn})
				}
				return sourceFilesystemEffect(scoped, db, func() error { return nil })
			}
			if err = run(); err != nil {
				t.Fatal("unfenced borrowed control", err)
			}
			bootstrapMaintenance(t, path)
			err = run()
			var refusal *sqliteguard.MaintenanceError
			if !errors.As(err, &refusal) || refusal.SessionID != "bootstrap-session" {
				t.Fatal("borrowed connection bypassed fence", err)
			}
			if waits := db.Stats().WaitCount; waits != 0 {
				t.Fatalf("borrowed path requested another connection: %d", waits)
			}
		})
	}
}

func TestM0ContinuityGenesisBorrowsSingleConnection(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err = db.ExecContext(ctx, `CREATE TABLE effects(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	witness, err := OpenContinuity(ctx, db, filepath.Join(root, "issuer"), "issuer", path)
	if err != nil {
		t.Fatal("genesis borrowed connection", err)
	}
	if err = witness.Write(ctx, "progress", func(conn *sql.Conn) error {
		_, e := conn.ExecContext(ctx, `INSERT INTO effects VALUES('effect')`)
		return e
	}); err != nil {
		t.Fatal("transition borrowed connection", err)
	}
	if waits := db.Stats().WaitCount; waits != 0 {
		t.Fatalf("continuity requested a second connection: %d", waits)
	}
	var count int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM effects`).Scan(&count); err != nil || count != 1 {
		t.Fatal("original effect missing", count, err)
	}
}
