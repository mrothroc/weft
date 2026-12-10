package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	sqlite "modernc.org/sqlite"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0SourceFilesystemFence(t *testing.T) {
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
	directory := filepath.Join(t.TempDir(), "created")
	effect := func() error { return os.Mkdir(directory, 0700) }
	if err = sourceFilesystemEffect(t.Context(), db, effect); err != nil {
		t.Fatal("unfenced creator refused", err)
	}
	if err = os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	bootstrapMaintenance(t, path)
	err = sourceFilesystemEffect(t.Context(), db, effect)
	var refusal *sqliteguard.MaintenanceError
	if !errors.As(err, &refusal) || refusal.SessionID != "bootstrap-session" {
		t.Fatal("missing session-bound refusal", err)
	}
	if _, err = os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source effect escaped fence", err)
	}
}

func TestM0SourceFilesystemWriterReservation(t *testing.T) {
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
	if _, err = db.Exec(`CREATE TABLE probe(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() {
		done <- sourceFilesystemEffect(ctx, db, func() error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	received := false
	defer func() {
		close(release)
		if received {
			return
		}
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	select {
	case <-entered:
	case err := <-done:
		received = true
		t.Fatal("effect failed before barrier", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := other.Close(); e != nil {
			t.Error(e)
		}
	}()
	_, err = other.ExecContext(ctx, `BEGIN IMMEDIATE`)
	var busy *sqlite.Error
	if !errors.As(err, &busy) || busy.Code()&255 != 5 {
		if err == nil {
			if _, e := other.Exec(`ROLLBACK`); e != nil {
				t.Error(e)
			}
		}
		t.Fatal("filesystem effect had no native writer exclusion", err)
	}
}
