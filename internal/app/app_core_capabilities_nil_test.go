package app

import (
	"testing"
	"wefthq.dev/weft/internal/plugin"
)

func TestHostStorageAbsentCompositionRefuses(t *testing.T) {
	pm := plugin.NewPluginManager()
	for name, run := range map[string]func() error{
		"nil-router":  func() error { return ensureHostStorage(nil, pm, true, nil) },
		"nil-manager": func() error { return ensureHostStorage(plugin.NewComponentRouter(pm), nil, true, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("absent composition panicked: %v", p)
				}
			}()
			if err := run(); err == nil {
				t.Fatal("incomplete storage composition booted")
			}
		})
	}
}

func TestActiveVocabularyConsumersNilManager(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("nil manager panicked: %v", p)
		}
	}()
	if activeVocabularyConsumers(nil) {
		t.Fatal("nil manager has vocabulary consumers")
	}
}

func TestActiveVocabularyConsumersNilEntry(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("nil entry panicked: %v", p)
		}
	}()
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("absent", nil)
	if activeVocabularyConsumers(pm) {
		t.Fatal("nil entry has vocabulary consumers")
	}
	pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{State: plugin.StateActive, Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture", Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{Name: "fixture"}}}}}})
	if !activeVocabularyConsumers(pm) {
		t.Fatal("active tool consumer lost behind nil entry")
	}
}
