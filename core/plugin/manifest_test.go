package plugin

import (
	"reflect"
	"testing"
)

func TestParseManifest_ActivateWhen(t *testing.T) {
	data := []byte(`name: test-plugin
version: 1.0.0
transport: stdio
binary: test-plugin
components:
  storage:
    enabled: true
    activate_when:
      mode: cloud
  gates:
    enabled: true
    activate_when:
      mode: [local, cloud]
`)

	manifest, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}

	storage := manifest.Components.Get("storage")
	if storage == nil {
		t.Fatal("storage component missing")
	}
	if got, want := storage.ActivateWhen["mode"], "cloud"; got != want {
		t.Fatalf("storage activate_when mode = %#v, want %#v", got, want)
	}
	gates := manifest.Components.Get("gates")
	if gates == nil {
		t.Fatal("gates component missing")
	}
	if got, want := gates.ActivateWhen["mode"], []interface{}{"local", "cloud"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("gates activate_when mode = %#v, want %#v", got, want)
	}
}

func TestManifestDoesNotDeclareGateTypes(t *testing.T) {
	if _, ok := reflect.TypeOf((*Manifest)(nil)).MethodByName("GateTypes"); ok {
		t.Fatalf("core/plugin.Manifest must not declare GateTypes; use internal/plugin.Manifest as the canonical plugin manifest parser")
	}
}
