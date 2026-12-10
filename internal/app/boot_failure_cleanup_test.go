package app

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/config"

	_ "modernc.org/sqlite"
)

func TestNew_PostSpawnStorageFailureCleansPluginProcess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cacheRoot := t.TempDir()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", cacheRoot)

	projectRoot := t.TempDir()
	dbPath := filepath.Join(projectRoot, "weft.db")
	writeFutureSchemaDB(t, dbPath)

	resolved := &config.ResolvedConfig{
		Config:      &config.Config{PluginsDisabled: hermeticDiskPlugins},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
	}
	a, err := New(dbPath, projectRoot, resolved, nil, "", "", testCapReg())
	if err == nil {
		defer func() { _ = a.Close() }()
		t.Fatal("New succeeded; want storage readiness failure")
	}
	if !strings.Contains(err.Error(), "no storage backend available") {
		t.Fatalf("New error = %v; want no-storage guard", err)
	}

	if pids := waitForNoProcessesMatching(t, cacheRoot, 5*time.Second); len(pids) > 0 {
		killPIDs(pids)
		t.Fatalf("plugin subprocesses still matched cache root %q after failed boot: %v", cacheRoot, pids)
	}
}

// TestNewWithContext_StorageNotRequiredSkipsProbeAndDoesNotOpenSDLCStore is the
// composition-root proof of the quest boot-decoupling: when requireStorageReady
// is false, NewWithContext must NOT run the SDLC storage-readiness probe, so
//   - a broken/incompatible SDLC store does NOT fail boot, and
//   - the SDLC store is never opened (no WAL/SHM sidecars materialize).
//
// It uses the SAME future-schema (unmigratable) DB that fails boot when storage
// IS required (TestNew_PostSpawnStorageFailureCleansPluginProcess above), so the
// only difference exercised is the requireStorageReady flag.
func TestNewWithContext_StorageNotRequiredSkipsProbeAndDoesNotOpenSDLCStore(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())

	projectRoot := t.TempDir()
	dbPath := filepath.Join(projectRoot, "weft.db")
	writeFutureSchemaDB(t, dbPath) // schema_version 9999 -> would fail the probe

	resolved := &config.ResolvedConfig{
		Config:      &config.Config{PluginsDisabled: hermeticDiskPlugins},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
	}

	// requireStorageReady=false: the probe is skipped, so boot succeeds despite
	// the broken SDLC store.
	a, err := NewWithContext(context.Background(), dbPath, projectRoot, resolved, nil, "", "", testCapReg(), false, false, false)
	if err != nil {
		t.Fatalf("NewWithContext(requireStorageReady=false) against a broken SDLC store = %v; want success (probe must be skipped)", err)
	}
	defer func() { _ = a.Close() }()

	// The SDLC store must not have been opened: the seed created weft.db with only
	// the metadata row, so opening+migrating it would fail or write WAL/SHM. Assert
	// no sidecars appeared, proving the store was never opened at boot.
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Stat(dbPath + suffix); statErr == nil {
			t.Fatalf("SDLC store sidecar %s exists; the store was opened despite requireStorageReady=false", dbPath+suffix)
		} else if !os.IsNotExist(statErr) {
			t.Fatalf("unexpected error stat-ing %s: %v", dbPath+suffix, statErr)
		}
	}
}

func writeFutureSchemaDB(t *testing.T, dbPath string) {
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

func waitForNoProcessesMatching(t *testing.T, pattern string, timeout time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []string
	for {
		pids := pgrep(pattern)
		if len(pids) == 0 {
			return nil
		}
		last = pids
		if time.Now().After(deadline) {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func pgrep(pattern string) []string {
	out, err := exec.Command("pgrep", "-f", pattern).Output()
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(out))
	return append([]string(nil), fields...)
}

func killPIDs(pids []string) {
	args := append([]string(nil), pids...)
	_ = exec.Command("kill", args...).Run()
}
