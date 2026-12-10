package app

import (
	"context"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// Every CLI boot builds daemon bindings. Building the named-placement port
// must not add a disk-discovery pass; only resolving a placement may scan,
// and then once per process (TestAACapstone counts the boot passes).
func TestNamedPlacementsDiscoverOnlyOnResolution(t *testing.T) {
	scans := 0
	p := newNamedPlacements(plugin.NewComponentRouter(plugin.NewPluginManager()), t.TempDir())
	p.discover = func(string) ([]plugin.DiscoveredPlugin, error) {
		scans++
		return nil, nil
	}
	if scans != 0 {
		t.Fatalf("building the named-placement port scanned disk %d times", scans)
	}
	for range 2 {
		if _, err := p.ResolvePlacement(context.Background(), "edge"); err == nil {
			t.Fatal("unregistered placement resolved")
		}
	}
	if scans != 1 {
		t.Fatalf("named-placement discovery ran %d times, want once on first resolution", scans)
	}
}
