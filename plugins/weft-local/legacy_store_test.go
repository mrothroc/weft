package weftlocal

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestLegacyStoreProviderRechecksLateIntent(t *testing.T) {
	root := t.TempDir()
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtimeDir)
	path := storepaths.ForProjectStore("", root).ProjectDB()
	p, err := New(path, WithProjectRoot(root), WithRuntimeInputs(runtimepath.CaptureProcess().Paths))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	intent := maintenancetest.PublishIntent(t, root)
	if intent == nil {
		t.Fatal("missing intent")
	}
	result, err := p.LegacyStoreMigration(t.Context(), migrate.ProjectStoreRequest{Operation: "apply"})
	if err != nil || result.Error == nil || result.Error.Kind != "maintenance_admission_refused" {
		t.Errorf("late intent was not enforced: %+v, result error=%+v, err=%v", result, result.Error, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Errorf("refused apply created project store files: %v", err)
	}
}
