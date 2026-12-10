package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestIssuerPreparationConnectionsRequireWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec("CREATE TABLE probe (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"filesystem", "continuity"} {
		t.Run(entry, func(t *testing.T) {
			called := false
			effect := func() error { called = true; return nil }
			var err error
			if entry == "filesystem" {
				err = withEnrollmentFilesystem(t.Context(), Config{Path: path}, effect)
			} else {
				dir := t.TempDir()
				_, err = withContinuityValidation(t.Context(), continuityRequest{
					mode: continuityEstablish, directory: dir, sourcePath: path,
					action: func(context.Context, continuityHead) error { return effect() },
				})
			}
			if called || err == nil || !strings.Contains(err.Error(), "delete") {
				t.Fatalf("non-WAL %s: effect=%v error=%v, want mode refusal before effect", entry, called, err)
			}
		})
	}
}

func TestRetainedEnrollmentReaderKeepsNativeReadOnlyMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec("CREATE TABLE probe (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	ctx, release, err := RetainEnrollmentReader(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	conn := retainedEnrollmentReader(ctx, path).conn
	err = conn.Raw(func(raw any) error {
		readOnly, err := raw.(interface{ IsReadOnly(string) (bool, error) }).IsReadOnly("main")
		if err == nil && !readOnly {
			return errors.New("native enrollment connection is writable")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("read-only enrollment changed journal mode: %q, %v", mode, err)
	}
}

func TestIssuerRenewalConnectionRequiresWALWithoutBusyWait(t *testing.T) {
	for _, want := range []string{"delete", "wal"} {
		t.Run(want, func(t *testing.T) {
			db, path := rollbackTestPool(t)
			var mode string
			if err := db.QueryRowContext(t.Context(), "PRAGMA main.journal_mode="+want).Scan(&mode); err != nil || mode != want {
				t.Fatalf("fixture journal mode = %q, %v, want %s", mode, err, want)
			}
			s := &Store{}
			defer func() { _ = s.Close() }()
			err := s.openRenewal(t.Context(), path)
			if want == "delete" {
				var refusal *JournalModeError
				if !errors.As(err, &refusal) || refusal.Observed != want {
					t.Fatalf("renewal accepted delete: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var wait int
			if err := s.renewal.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&wait); err != nil || wait != 0 {
				t.Fatalf("renewal busy_timeout=%d error=%v, want zero", wait, err)
			}
		})
	}
}
