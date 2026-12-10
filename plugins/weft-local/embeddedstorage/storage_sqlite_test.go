package embeddedstorage

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"wefthq.dev/weft/internal/capability"
)

// TestLazySQLiteStorage_DefersCreation verifies that the lazy SQLite storage
// does not create the database file until the first storage operation, and
// that the operation succeeds once triggered.
func TestLazySQLiteStorage_DefersCreation(t *testing.T) {
	tmpDir, dbPath := embeddedStoreProject(t)
	capReg := capability.New()

	transport := NewEmbeddedTransport()
	lazy, err := RegisterLazySQLiteStorage(transport, dbPath, tmpDir, false, capReg)
	if err != nil {
		t.Fatalf("RegisterLazySQLiteStorage: %v", err)
	}
	t.Cleanup(func() {
		if err := lazy.Close(); err != nil {
			t.Errorf("close lazy storage: %v", err)
		}
	})

	// DB file must NOT exist before any storage call.
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("expected database file to not exist before first call, but it does")
	}

	// storage:local capability must NOT be registered yet.
	if capReg.Has("storage:local") {
		t.Fatal("expected storage:local capability to not be registered before first call")
	}

	// The first mutation creates the store and publishes the capability.
	params := json.RawMessage(`{"entity":"projects","body":{"name":"created"}}`)
	result, err := transport.Send(context.Background(), &Request{
		Component: "storage",
		Method:    "create",
		Params:    params,
	})
	if err != nil {
		t.Fatalf("expected create project to succeed, got error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil response from create project")
	}

	// DB file must NOW exist.
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		t.Fatal("expected database file to exist after first call, but it does not")
	}

	// storage:local capability must be registered.
	if !capReg.Has("storage:local") {
		t.Fatal("expected storage:local capability to be registered after first call")
	}
}

// TestLazySQLiteStorage_CloseWithoutOpen verifies that closing a lazy storage
// that was never used is a no-op: no error and no database file created.
func TestLazySQLiteStorage_CloseWithoutOpen(t *testing.T) {
	tmpDir, dbPath := embeddedStoreProject(t)
	capReg := capability.New()

	transport := NewEmbeddedTransport()
	lazy, err := RegisterLazySQLiteStorage(transport, dbPath, tmpDir, false, capReg)
	if err != nil {
		t.Fatalf("RegisterLazySQLiteStorage: %v", err)
	}

	// Close without ever making a storage call.
	if err := lazy.Close(); err != nil {
		t.Fatalf("expected Close to succeed, got error: %v", err)
	}

	// DB file must NOT exist.
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("expected database file to not exist after close without open, but it does")
	}

	// storage:local capability must NOT be registered.
	if capReg.Has("storage:local") {
		t.Fatal("expected storage:local capability to not be registered after close without open")
	}
}

func TestLazySQLiteStorage_CloseAfterOpen(t *testing.T) {
	tmpDir, dbPath := embeddedStoreProject(t)
	capReg := capability.New()

	transport := NewEmbeddedTransport()
	lazy, err := RegisterLazySQLiteStorage(transport, dbPath, tmpDir, false, capReg)
	if err != nil {
		t.Fatalf("RegisterLazySQLiteStorage: %v", err)
	}

	params := json.RawMessage(`{"entity":"projects"}`)
	if _, err := lazy.SQLiteDB(); err != nil {
		t.Fatalf("initial writable open: %v", err)
	}

	if err := lazy.Close(); err != nil {
		t.Fatalf("Close() after open error = %v", err)
	}

	if _, err := transport.Send(context.Background(), &Request{
		Component: "storage",
		Method:    "list",
		Params:    params,
	}); err == nil {
		t.Fatal("expected storage operation after Close to fail")
	}
}
