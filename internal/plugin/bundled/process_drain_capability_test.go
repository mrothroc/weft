package bundled_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"reflect"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
)

// The declaration enables a safety contract, so hashing the staged tree alone
// is insufficient: the source and embedded declarations must both advertise it.
func TestBundledProcessDrainCapabilityMatchesSource(t *testing.T) {
	source, err := os.ReadFile("../../../plugins/weft-local/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	staged, err := bundled.FS.ReadFile("staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	declaration := func(raw []byte) plugin.CapabilityDecl {
		t.Helper()
		manifest, err := plugin.ParseManifest(raw)
		if err != nil {
			t.Fatal(err)
		}
		daemon := manifest.Components.Get("daemon")
		if daemon == nil || !daemon.Enabled {
			t.Fatal("daemon component is not enabled")
		}
		var found []plugin.CapabilityDecl
		for _, c := range daemon.Capabilities {
			if c.Name == public.CapabilityProcessDrainHold {
				found = append(found, c)
			}
		}
		if len(found) != 1 {
			t.Fatalf("expected exactly one process-drain declaration, got %d", len(found))
		}
		if found[0].Category != "execution" || found[0].Trust != "local" {
			t.Fatalf("wrong process-drain declaration: %+v", found[0])
		}
		return found[0]
	}
	if !reflect.DeepEqual(declaration(source), declaration(staged)) {
		t.Fatal("source and embedded process-drain contracts differ")
	}
	entries, _, err := bundled.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Path == "staged/weft-local/plugin.yaml" {
			if entry.SizeBytes != int64(len(staged)) || entry.SHA256 != fmt.Sprintf("%x", sha256.Sum256(staged)) {
				t.Fatal("embedded manifest inventory is stale")
			}
			return
		}
	}
	t.Fatal("embedded manifest is absent from inventory")
}
