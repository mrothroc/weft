package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func createReadOnlyFixtureDB(t *testing.T) string {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	store, err := New(dbPath, "", false)
	if err != nil {
		t.Fatalf("New fixture DB: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close fixture DB: %v", err)
	}
	assertNoSQLiteSidecars(t, dbPath)
	return dbPath
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()

	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil { // #nosec G703 -- test helper; dst is a t.TempDir() path
		t.Fatalf("WriteFile(%q): %v", dst, err)
	}
}

func hashDBFile(t *testing.T, dbPath string) [32]byte {
	t.Helper()
	assertNoSQLiteSidecars(t, dbPath)

	data, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", dbPath, err)
	}
	return sha256.Sum256(data)
}

func assertNoSQLiteSidecars(t *testing.T, dbPath string) {
	t.Helper()

	for _, suffix := range []string{"-wal", "-shm"} {
		path := dbPath + suffix
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("SQLite sidecar exists before hash: %s", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Stat(%q): %v", path, err)
		}
	}
}

func stampSchemaVersion(t *testing.T, dbPath string, version int) {
	t.Helper()

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`, version); err != nil {
		_ = db.Close()
		t.Fatalf("stamping schema_version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing stamped DB: %v", err)
	}
	assertNoSQLiteSidecars(t, dbPath)
}

func TestNewReadOnlyMissingFile(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "missing", "weft.db")

	store, err := NewReadOnly(dbPath)
	if err == nil {
		if store != nil {
			_ = store.Close()
		}
		t.Fatal("NewReadOnly missing file succeeded, want error")
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("NewReadOnly missing file error = %q, want clear missing-file error", err)
	}
	if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing DB file was created or stat failed: %v", statErr)
	}
}

func TestNewReadOnlyHappyPath(t *testing.T) {
	dbPath := createReadOnlyFixtureDB(t)
	before := hashDBFile(t, dbPath)

	store, err := NewReadOnly(dbPath)
	if err != nil {
		t.Fatalf("NewReadOnly: %v", err)
	}
	designs, err := store.ListDesigns(context.Background(), storage.DesignFilter{})
	if err != nil {
		_ = store.Close()
		t.Fatalf("ListDesigns: %v", err)
	}
	if len(designs) != 0 {
		_ = store.Close()
		t.Fatalf("ListDesigns len = %d, want 0", len(designs))
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close read-only store: %v", err)
	}

	after := hashDBFile(t, dbPath)
	if before != after {
		t.Fatalf("DB file hash changed after read-only open/list/close: before=%x after=%x", before, after)
	}
}

func TestNewReadOnlySchemaMismatchNoMigration(t *testing.T) {
	fixturePath := createReadOnlyFixtureDB(t)
	dbPath := filepath.Join(t.TempDir(), "mismatch.db")
	copyFile(t, fixturePath, dbPath)
	stampSchemaVersion(t, dbPath, 30)
	before := hashDBFile(t, dbPath)

	store, err := NewReadOnly(dbPath)
	if err == nil {
		if store != nil {
			_ = store.Close()
		}
		t.Fatal("NewReadOnly schema mismatch succeeded, want error")
	}
	var mismatch *SchemaVersionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("NewReadOnly error = %T %[1]v, want *SchemaVersionMismatchError", err)
	}
	if mismatch.Have != 30 || mismatch.Want != SchemaVersion {
		t.Fatalf("SchemaVersionMismatchError = have %d want %d, want have 30 want %d", mismatch.Have, mismatch.Want, SchemaVersion)
	}

	after := hashDBFile(t, dbPath)
	if before != after {
		t.Fatalf("DB file hash changed after read-only schema mismatch: before=%x after=%x", before, after)
	}
}

func TestNewReadOnlyRejectsWrites(t *testing.T) {
	dbPath := createReadOnlyFixtureDB(t)

	store, err := NewReadOnly(dbPath)
	if err != nil {
		t.Fatalf("NewReadOnly: %v", err)
	}
	defer func() { _ = store.Close() }()

	_, err = store.CreateProject(context.Background(), model.CreateProject{Name: "read-only write"})
	if err == nil {
		t.Fatal("CreateProject through read-only store succeeded, want error")
	}
}
