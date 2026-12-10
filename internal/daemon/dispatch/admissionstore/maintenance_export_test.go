package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdmissionMigrationExportReadOnlyAndAbsent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "daemon.db")
	s := New(path)
	if _, err := s.ExportForMaintenance(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing store was not typed absent: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("export created a directory", err)
	}
	s = New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := s.openMaintenanceExport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	if _, err = db.ExecContext(t.Context(), `INSERT INTO _dispatch_admission_meta VALUES('forbidden','write')`); err == nil {
		t.Fatal("export handle accepted a write")
	}
}

func TestAdmissionMigrationExportConsistentSnapshot(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := candidate()
	if _, _, err := s.Resolve(t.Context(), c, func() string { return "run" }); err != nil {
		t.Fatal(err)
	}
	if err := s.immediate(t.Context(), func(conn *sql.Conn) error {
		_, e := conn.ExecContext(t.Context(), `INSERT INTO _dispatch_admission_meta VALUES('export_probe','before')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	called := false
	raw, err := s.exportForMaintenance(t.Context(), func(table string) {
		if table != "_dispatch_admission_meta" {
			return
		}
		called = true
		e := s.immediate(context.Background(), func(conn *sql.Conn) error {
			if _, e := conn.ExecContext(t.Context(), `UPDATE _dispatch_admission_meta SET value='after' WHERE key='export_probe'`); e != nil {
				return e
			}
			_, e := conn.ExecContext(t.Context(), `UPDATE dispatch_admissions SET frozen_request='{"value":"after"}'`)
			return e
		})
		if e != nil {
			t.Error(e)
		}
	})
	if err != nil || !called {
		t.Fatal("export did not reach concurrent writer", err, called)
	}
	if !json.Valid(raw) || !strings.Contains(string(raw), "before") || strings.Contains(string(raw), "after") {
		t.Fatal("split source snapshot", string(raw))
	}
}
