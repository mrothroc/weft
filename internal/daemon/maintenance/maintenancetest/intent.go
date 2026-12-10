// Package maintenancetest supplies private deny-only intent fixtures. It opens
// no source store and never grants owner session or effect authority.
package maintenancetest

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// PublishIntent uses the caller's explicit runtime and retains custody until test
// cleanup. The caller must select its private runtime before any host startup.
func PublishIntent(t testing.TB, root string) *maintenance.IntentLock {
	t.Helper()
	layout, err := runtimepath.Capture().Layout()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := maintenance.NewRegistry(filepath.Join(layout.Root, "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := registry.Acquire(t.Context(), maintenance.Intent{ID: "plan", Digest: "digest", Interests: []maintenance.Interest{{Root: root, Sources: []string{"source"}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = lock.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	return lock
}
