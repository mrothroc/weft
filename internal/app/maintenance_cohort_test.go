package app

import (
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0AppRefusesBeforePluginStartup(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	maintenancetest.PublishIntent(t, root)
	// A refusal must precede even consuming the configuration or spawning owners.
	_, err := NewWithContext(t.Context(), "", root, nil, nil, "", "", nil, false, false, false)
	var refusal *maintenance.Refusal
	if !errors.As(err, &refusal) || refusal.Session != "plan" {
		t.Fatalf("app bypassed intent: %v", err)
	}
}
