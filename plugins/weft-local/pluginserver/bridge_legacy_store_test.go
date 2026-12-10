package pluginserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestLegacyMigrationTeardownPreservesRecoveryPaths(t *testing.T) {
	project := t.TempDir()
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtimeDir)
	paths := migrate.NewProjectStoreResult(project, false)
	if err := os.Mkdir(filepath.Dir(paths.SourceDB), 0700); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../../../internal/cli/processtest/testdata/legacy_project_v39.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", paths.SourceDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO projects (id, name, created_at, updated_at)
		VALUES ('legacy','Legacy project','2025-01-01T00:00:00.000000000Z','2025-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New(paths.SDLCDB, weftlocal.WithProjectRoot(project),
		weftlocal.WithRuntimeInputs(runtimepath.CaptureProcess().Paths))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	registry := NewRegistry()
	registerLegacyStoreMigration(registry, p)

	injected := false
	ctx := coreplugin.WithProgress(t.Context(), func(message string) {
		if strings.Contains(message, "backed up") {
			index := filepath.Join(runtimeDir, "maintenance", "index.json")
			if err := os.Rename(index, index+".saved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(index, 0700); err != nil {
				t.Fatal(err)
			}
			injected = true
		}
	})
	_, err = registry.HandleRequest(ctx, "migration", "storage", migrate.ProjectStoreMethod, json.RawMessage(`{"operation":"apply"}`))
	if !injected {
		t.Fatal("cutover never reached backup publication")
	}
	if _, err := os.Stat(paths.SDLCDB); err != nil {
		t.Fatalf("cutover did not publish the canonical store: %v", err)
	}
	if _, err := os.Stat(paths.SourceDB); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cutover did not archive the source: %v", err)
	}
	var failure *transport.ProtocolError
	if !errors.As(err, &failure) {
		t.Fatalf("teardown lost the result on the wire: %v", err)
	}
	data, err := json.Marshal(failure)
	if err != nil {
		t.Fatal(err)
	}
	var wire transport.ProtocolError
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.ErrorKind() != "maintenance_finish_failed" {
		t.Fatalf("wrong teardown diagnostic: %s", data)
	}
	result, ok := wire.Details["project_store_result"].(map[string]any)
	if !ok || result["status"] != "migrated" {
		t.Fatalf("missing completed migration result: %s", data)
	}
	for _, field := range []string{"backup_db", "archive_dir"} {
		path, _ := result[field].(string)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing retained %s path %q: %v", field, path, err)
		}
	}
}
