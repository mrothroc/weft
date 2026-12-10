package app

import (
	"errors"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestPersistentStorageDeclarationCannotBecomeAbsence(t *testing.T) {
	pm := plugin.NewPluginManager()
	manifest, err := plugin.ParseManifest([]byte("name: declared-storage\nversion: 1.0.0\ntransport: stdio\nbinary: missing\ncomponents:\n  storage:\n    enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	pm.InsertTestPlugin("declared-storage", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest}, State: plugin.StateLoaded})
	router := plugin.NewComponentRouter(pm)
	if err := ensureHostStorage(router, pm, true, nil); err == nil {
		t.Fatal("inactive declaration bypassed storage boot check")
	}
	if err := ensureHostStorage(router, pm, true, map[string]struct{}{"declared-storage": {}}); err != nil {
		t.Fatal("disabled declaration blocked core host:", err)
	}
}

func TestActivePluginToolsRequireVocabularyAtBoot(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture", Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{Name: "fixture"}}}}}, State: plugin.StateActive})
	var refusal *plugin.ProtocolError
	err := mcp.ValidatePluginVocabulary(nil, activeVocabularyConsumers(pm))
	if !errors.As(err, &refusal) || refusal.Details["missing_capability"] != "plugin_vocabulary" {
		t.Fatalf("missing metadata did not fail closed: %v", err)
	}
}

func TestAppAbsentCapabilityAccessors(t *testing.T) {
	for name, a := range map[string]*App{"nil-receiver": nil, "empty-app": {}, "manager-without-router": {pluginManager: plugin.NewPluginManager()}} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("absent capability accessor panicked: %v", p)
				}
			}()
			if a.HasStorageProvider() {
				t.Fatal("absent router reports storage")
			}
			if got, want := a.PluginVocabulary(), plugin.BundledPluginVocabulary(); !reflect.DeepEqual(got, want) {
				t.Fatalf("bundled fallback=%+v want=%+v", got, want)
			}
		})
	}
}
