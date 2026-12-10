package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestAdmissionMaintenanceInventoryIncludesSchemaObjects(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	original, err := s.CaptureMaintenanceInventory(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.immediate(t.Context(), func(c *sql.Conn) error {
		_, err := c.ExecContext(t.Context(), `CREATE INDEX owner_inventory_probe ON dispatch_admissions(run_id)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changed, err := s.CaptureMaintenanceInventory(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	first, _, _, _ := original.Facts()
	next, _, _, _ := changed.Facts()
	if first == next {
		t.Fatal("index-only source drift was invisible")
	}
}

func TestAdmissionMaintenanceExportRefusesLossyText(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.immediate(t.Context(), func(c *sql.Conn) error {
		_, err := c.ExecContext(t.Context(), `INSERT INTO _dispatch_admission_meta(key,value) VALUES('invalid-text',?)`, string([]byte{0xff}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CaptureMaintenanceInventory(context.Background(), "source"); !errors.Is(err, ErrConflict) {
		t.Fatal("source text was silently normalized", err)
	}
}
