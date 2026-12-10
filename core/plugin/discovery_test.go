package plugin

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeDiscoveryManifest(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `name: sample-plugin
version: 1.0.0
transport: stdio
binary: bin/sample
components:
  meta:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverIgnoresHiddenBackup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".weft", "plugins")
	backup := filepath.Join(dir, ".sample-plugin.bak")
	active := filepath.Join(dir, "sample-plugin")
	writeDiscoveryManifest(t, backup)
	writeDiscoveryManifest(t, active)

	found, err := Discover("")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, dp := range found {
		paths = append(paths, dp.Dir)
	}
	if len(paths) != 1 || paths[0] != active {
		t.Fatalf("discovered directories = %q, want only %q", paths, active)
	}
}

func TestDiscoverRefusesSameNameInOneSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".weft", "plugins")
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	writeDiscoveryManifest(t, first)

	root := t.TempDir()
	projectPlugin := filepath.Join(root, ".weft", "plugins", "local")
	writeDiscoveryManifest(t, projectPlugin)
	found, err := Discover(root)
	if err != nil || len(found) != 1 || found[0].Dir != projectPlugin {
		t.Fatalf("cross-source discovery = %v, %v, want only %q", found, err, projectPlugin)
	}

	writeDiscoveryManifest(t, second)
	for _, tc := range []struct {
		name   string
		strict bool
	}{{name: "default"}, {name: "strict", strict: true}} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := Discover(root, tc.strict)
			if err == nil || len(found) != 0 {
				t.Fatalf("expected discovery to refuse the duplicate, got %d plugins and error %v", len(found), err)
			}
			for _, want := range []string{"sample-plugin", first, second} {
				if !strings.Contains(err.Error(), strconv.Quote(want)) {
					t.Errorf("discovery error %q omits %q", err, want)
				}
			}
		})
	}
}
