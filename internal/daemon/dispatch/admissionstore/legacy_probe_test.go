package admissionstore

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
)

func TestContendedLegacyWriterRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	holder.SetMaxOpenConns(1)
	if _, err := holder.Exec("PRAGMA journal_mode=DELETE; CREATE TABLE escalations(id TEXT); BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	// Opening the pool must leave the first read to the reserved writer.
	ctx := t.Context()
	db, err := New(path).open(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := holder.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	err = immediateOn(ctx, db, func(*sql.Conn) error {
		t.Error("legacy journal admitted a writer")
		return nil
	})
	var legacy *escalation.LegacyEscalationSchemaError
	if !errors.As(err, &legacy) || legacy.Table != "escalations" {
		t.Fatalf("expected legacy history refusal, got %v", err)
	}
}

func TestAdmissionRefusesLegacyWithoutCheckpoint(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	source := filepath.Join(dir, "source.db")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE _escalation_meta(key TEXT)"); err != nil {
		t.Fatal(err)
	}
	// Copy the committed image without its live reader. Closing the last
	// writable attachment would otherwise checkpoint the legacy table.
	path := filepath.Join(dir, "daemon.db")
	before := make(map[string][]byte)
	for _, suffix := range []string{"", "-wal"} {
		data, err := root.ReadFile("source.db" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile("daemon.db"+suffix, data, 0600); err != nil {
			t.Fatal(err)
		}
		before[suffix] = data
	}
	s := New(path)
	ctx := t.Context()
	for name, attempt := range map[string]func() error{
		"initialize": func() error { return s.Initialize(ctx) },
		"existing": func() error {
			handle, err := s.open(ctx, false)
			if handle != nil {
				_ = handle.Close()
			}
			return err
		},
		"enable WAL": func() error { _, err := s.EnableWAL(ctx); return err },
		"file effect": func() error {
			return s.withFileEffect(ctx, true, func() error {
				t.Error("legacy journal admitted a file effect")
				return nil
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			var legacy *escalation.LegacyEscalationSchemaError
			if err := attempt(); !errors.As(err, &legacy) || legacy.Table != "_escalation_meta" {
				t.Fatalf("expected legacy metadata refusal, got %v", err)
			}
			for suffix, want := range before {
				if got, err := root.ReadFile("daemon.db" + suffix); err != nil || !bytes.Equal(got, want) {
					t.Errorf("daemon.db%s changed on refusal: %v", suffix, err)
				}
			}
		})
	}
}
