package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"

	_ "modernc.org/sqlite"
)

// writeForeignWorkerDB seeds a DB whose task_status_log carries the old-monolith
// shape (old_status/new_status) while _weft_meta.schema_version collides with
// the current plugin SchemaVersion — the foreign/incompatible DB scenario.
func writeForeignWorkerDB(t *testing.T, dir string) string {
	t.Helper()
	dbPath := filepath.Join(dir, "weft.db")
	s, err := sqlite.New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("sqlite.New (seed): %v", err)
	}
	db := s.DB()
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling FK: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE task_status_log`); err != nil {
		t.Fatalf("dropping task_status_log: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE task_status_log (
		id          TEXT PRIMARY KEY,
		task_id     TEXT NOT NULL,
		old_status  TEXT NOT NULL,
		new_status  TEXT NOT NULL,
		changed_by  TEXT NOT NULL,
		changed_at  TEXT NOT NULL,
		reason      TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("creating foreign task_status_log: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing seed store: %v", err)
	}
	return dbPath
}

// TestRegisterDaemonWorkerHandlers_ForeignDB_NoPanicAtRegistration pins the Bug
// A fix at the worker bridge: registration against a plugin whose backing DB is
// foreign/incompatible must NOT open the store and must NOT panic — the store
// is opened lazily on the first worker_* request, not at registration.
func TestRegisterDaemonWorkerHandlers_ForeignDB_NoPanicAtRegistration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := writeForeignWorkerDB(t, dir)

	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New (lazy) must not fail: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	// Must not panic even though the DB is incompatible (lazy registration).
	components := pluginserver.RegisterDaemonWorkerHandlers(registry, plugin)
	if len(components) != 1 || components[0] != "daemon" {
		t.Fatalf("RegisterDaemonWorkerHandlers components = %v, want [daemon]", components)
	}
}

// TestWorkerLease_ForeignDB_ReturnsStorageInitFailed pins that the FIRST
// worker_* request against a foreign DB resolves the backend, fails to open the
// store, and returns a clear STORAGE_INIT_FAILED protocol error carrying the
// incompatible-DB message — never a raw SQLite error and never a panic.
func TestWorkerLease_ForeignDB_ReturnsStorageInitFailed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := writeForeignWorkerDB(t, dir)

	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New (lazy): %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonWorkerHandlers(registry, plugin)

	params, err := json.Marshal(daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.HandleRequest(context.Background(), "req-1", "daemon", "worker_lease", params)
	if err == nil {
		t.Fatal("worker_lease against a foreign DB returned no error; want STORAGE_INIT_FAILED")
	}

	var protoErr *transport.ProtocolError
	if !errors.As(err, &protoErr) {
		t.Fatalf("worker_lease error is not *transport.ProtocolError: %v", err)
	}
	if protoErr.Code != "STORAGE_INIT_FAILED" {
		t.Errorf("worker_lease error code = %q, want STORAGE_INIT_FAILED (%v)", protoErr.Code, err)
	}
	if strings.Contains(err.Error(), "has no column named from_status") {
		t.Errorf("worker_lease leaked the raw SQLite column error: %v", err)
	}
	if !strings.Contains(err.Error(), "incompatible") && !strings.Contains(err.Error(), "older") {
		t.Errorf("worker_lease error is not actionable: %v", err)
	}
}
