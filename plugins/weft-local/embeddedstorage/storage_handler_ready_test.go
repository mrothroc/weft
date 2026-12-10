package embeddedstorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"wefthq.dev/weft/internal/sqliteguard"

	_ "modernc.org/sqlite"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestStorageReadinessPing_HealthyStore verifies the neutral readiness method
// opens the store and reports ready WITHOUT the caller naming any entity.
func TestStorageReadinessPing_HealthyStore(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	defer func() { _ = store.Close() }()

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	// The readiness request carries no entity field.
	resp, err := transport.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    StorageMethodPing,
		Params:    json.RawMessage(`{}`),
		RequestID: "ready-1",
	})
	if err != nil {
		t.Fatalf("readiness ping returned error: %v", err)
	}
	var got readinessResult
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("decode readiness result: %v", err)
	}
	if !got.Ready {
		t.Fatalf("readiness result = %+v, want ready=true", got)
	}
}

// TestStorageReadinessPing_BrokenStoreFailsClosed verifies that a store whose
// open fails (here, an incompatible future-schema database) surfaces a non-nil
// protocol error through the readiness method — so the host boot probe fails
// closed — while still naming no entity.
func TestStorageReadinessPing_BrokenStoreFailsClosed(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "weft.db")
	seedFutureSchemaDB(t, dbPath)

	transport := NewEmbeddedTransport()
	// Use the lazy path so the (failing) open is deferred to the readiness call
	// rather than failing at registration time.
	if _, err := RegisterLazySQLiteStorage(transport, dbPath, root, false, nil); err != nil {
		t.Fatalf("RegisterLazySQLiteStorage: %v", err)
	}

	_, err := transport.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    StorageMethodPing,
		Params:    json.RawMessage(`{}`),
		RequestID: "ready-2",
	})
	if err == nil {
		t.Fatal("readiness ping against an incompatible store returned nil; want fail-closed error")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("readiness error is not a ProtocolError: %T: %v", err, err)
	}
}

// seedFutureSchemaDB writes a SQLite database whose recorded schema version is
// far ahead of any this binary understands, so a subsequent open fails the
// lineage/version check with a clear, actionable error.
func seedFutureSchemaDB(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE _weft_meta (key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatalf("create metadata table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO _weft_meta (key, value) VALUES ('schema_version', '9999')`); err != nil {
		t.Fatalf("seed schema version: %v", err)
	}
}

func TestStorageReadinessPreservesMigrationBackupFailure(t *testing.T) {
	cause := &sqliteguard.MigrationBackupError{SourcePath: "source.db", SourceVersion: 39, Cause: syscall.ENOSPC}
	var protocol *ProtocolError
	if err := mapReadinessError(fmt.Errorf("initializing schema: %w", cause)); !errors.As(err, &protocol) ||
		protocol.Details["error_kind"] != "migration_backup_failed" ||
		!strings.Contains(protocol.Message, "disk space exhausted") {
		t.Fatalf("readiness lost backup failure: %v", err)
	}
}
