package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func newInterchangeImportStoreForTest(t *testing.T) *SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestInterchangeImportsCreateGet(t *testing.T) {
	store := newInterchangeImportStoreForTest(t)
	ctx := context.Background()

	created, err := store.CreateInterchangeImport(ctx, model.CreateInterchangeImport{
		EnvelopeSHA256: "abc123",
		FormatVersion:  "weft.interchange/v1",
		ImportedCount:  2,
		CountsJSON:     `{"projects":1,"tasks":1}`,
		SourceMapJSON:  `{"p-src":"p-target","t-src":"t-target"}`,
	})
	if err != nil {
		t.Fatalf("CreateInterchangeImport: %v", err)
	}
	if created.EnvelopeSHA256 != "abc123" {
		t.Fatalf("EnvelopeSHA256 = %q, want abc123", created.EnvelopeSHA256)
	}
	if created.CreatedAt.IsZero() {
		t.Fatal("CreatedAt is zero")
	}

	got, err := store.GetInterchangeImport(ctx, "abc123")
	if err != nil {
		t.Fatalf("GetInterchangeImport: %v", err)
	}
	if got == nil {
		t.Fatal("GetInterchangeImport returned nil")
	}
	if got.FormatVersion != created.FormatVersion ||
		got.ImportedCount != created.ImportedCount ||
		got.CountsJSON != created.CountsJSON ||
		got.SourceMapJSON != created.SourceMapJSON ||
		!got.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("GetInterchangeImport mismatch:\n got: %#v\nwant: %#v", got, created)
	}
}

func TestInterchangeImportsGetAbsent(t *testing.T) {
	store := newInterchangeImportStoreForTest(t)
	ctx := context.Background()

	got, err := store.GetInterchangeImport(ctx, "missing")
	if err != nil {
		t.Fatalf("GetInterchangeImport: %v", err)
	}
	if got != nil {
		t.Fatalf("GetInterchangeImport = %#v, want nil", got)
	}
}

func TestInterchangeImportsFreshSchemaHasTable(t *testing.T) {
	store := newInterchangeImportStoreForTest(t)

	if count := sqliteMasterCountForTest(t, store.db, "table", "interchange_imports"); count != 1 {
		t.Fatalf("interchange_imports table count = %d, want 1", count)
	}
}

func TestMigrationV37ToV38AddsInterchangeImports(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New (fresh): %v", err)
	}
	if _, err := store.db.Exec(`DROP TABLE IF EXISTS interchange_imports`); err != nil {
		t.Fatalf("drop interchange_imports: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, store.db)
	if _, err := store.db.Exec(`UPDATE _weft_meta SET value = '37' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("stamp schema_version=37: %v", err)
	}
	_ = store.Close()

	migrated, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New (post-migration): %v", err)
	}
	defer func() { _ = migrated.Close() }()

	if count := sqliteMasterCountForTest(t, migrated.db, "table", "interchange_imports"); count != 1 {
		t.Fatalf("interchange_imports table count = %d, want 1", count)
	}

	var version string
	if err := migrated.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", version, SchemaVersion)
	}

	// Smoke the migrated table shape with the public storage methods.
	if _, err := migrated.CreateInterchangeImport(context.Background(), model.CreateInterchangeImport{
		EnvelopeSHA256: "migrated",
		FormatVersion:  "weft.interchange/v1",
		ImportedCount:  0,
		CountsJSON:     `{}`,
		SourceMapJSON:  `{}`,
	}); err != nil {
		t.Fatalf("CreateInterchangeImport after migration: %v", err)
	}
}

func TestInterchangeImportsTxRollback(t *testing.T) {
	store := newInterchangeImportStoreForTest(t)
	ctx := context.Background()
	rollbackErr := errors.New("force rollback")

	err := store.WithTx(ctx, func(txStoreInterface storage.Store) error {
		tx := txStoreInterface.(storage.InterchangeImportStore)
		if _, err := tx.CreateInterchangeImport(ctx, model.CreateInterchangeImport{
			EnvelopeSHA256: "rolled-back",
			FormatVersion:  "weft.interchange/v1",
			ImportedCount:  1,
			CountsJSON:     `{}`,
			SourceMapJSON:  `{}`,
		}); err != nil {
			t.Fatalf("CreateInterchangeImport in tx: %v", err)
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("WithTx error = %v, want %v", err, rollbackErr)
	}
	got, getErr := store.GetInterchangeImport(ctx, "rolled-back")
	if getErr != nil {
		t.Fatalf("GetInterchangeImport after rollback: %v", getErr)
	}
	if got != nil {
		t.Fatalf("rolled-back ledger row persisted: %#v", got)
	}
}
