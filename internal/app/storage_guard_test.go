package app

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestStorageGuardNoStorageProvider(t *testing.T) {
	router := plugin.NewComponentRouter(plugin.NewPluginManager())

	err := ensureStorageProvider(router)
	if err == nil {
		t.Fatal("ensureStorageProvider returned nil, want storage error")
	}
	if !strings.Contains(err.Error(), "no storage backend available") {
		t.Fatalf("error = %q, want storage backend message", err.Error())
	}
}

func TestStorageGuardStorageProviderActive(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("storage-plugin", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "storage-plugin"}, Source: plugin.SourceUser},
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"storage": true},
	})

	if err := ensureStorageProvider(plugin.NewComponentRouter(pm)); err != nil {
		t.Fatalf("ensureStorageProvider returned error with active storage provider: %v", err)
	}
}
