package plugin

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// writePluginYAML is a small helper for the reload tests. It writes a minimal
// plugin.yaml + executable shim into a fresh temp dir and returns the dir.
func writePluginYAML(t *testing.T, name, version string, binaryRelPath string) string {
	t.Helper()
	dir := t.TempDir()
	manifest := "name: " + name + "\n" +
		"version: " + version + "\n" +
		"transport: stdio\n" +
		"binary: " + binaryRelPath + "\n" +
		"components:\n" +
		"  gates:\n" +
		"    enabled: true\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	binAbs := filepath.Join(dir, binaryRelPath)
	if err := os.MkdirAll(filepath.Dir(binAbs), 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	// A minimal stdio plugin that handshakes successfully: respond to
	// the init message with a JSON frame echoing components.
	const script = `#!/bin/sh
read line
printf '{"type":"response","request_id":"%s","result":{"version":"v7","components":["gates"]}}\n' "$(echo "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')"
# Hang so the read loop has something to read after handshake.
cat >/dev/null
`
	if err := os.WriteFile(binAbs, []byte(script), 0755); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	return dir
}

func TestReloadPlugin_RejectsUnknownPlugin(t *testing.T) {
	pm := NewPluginManager()
	_, err := pm.ReloadPlugin("nope")
	if err == nil {
		t.Fatal("expected error for unknown plugin")
	}
	if !strings.Contains(err.Error(), "not loaded") {
		t.Errorf("error should mention 'not loaded', got: %v", err)
	}
}

func TestReloadPlugin_RejectsEmbeddedPlugin(t *testing.T) {
	pm := NewPluginManager()
	pm.LoadEmbedded(&Manifest{
		Name:      "embed",
		Version:   "1.0.0",
		Transport: "stdio",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	})
	_, err := pm.ReloadPlugin("embed")
	if err == nil {
		t.Fatal("expected error for embedded plugin")
	}
	if !strings.Contains(err.Error(), "embedded") {
		t.Errorf("error should mention 'embedded', got: %v", err)
	}
}

func TestReloadPlugin_RediscoversManifest_VersionBumpVisible(t *testing.T) {
	dir := writePluginYAML(t, "reload-me", "1.0.0", "bin/reload-me")

	pm := NewPluginManager()
	dp := DiscoveredPlugin{
		Manifest: &Manifest{
			Name:      "reload-me",
			Version:   "1.0.0",
			Transport: "stdio",
			Binary:    "bin/reload-me",
			Components: NewComponentMap(map[string]*Component{
				"gates": &Component{Enabled: true},
			}),
		},
		Dir:    dir,
		Source: SourceUser,
	}
	if err := pm.Load([]DiscoveredPlugin{dp}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Mark active without going through full handshake (handshake-on-real-
	// transport is exercised separately; here we just want the reload path
	// to preserve the previously-active set).
	mp, _ := pm.GetPlugin("reload-me")
	mp.State = StateActive
	mp.ActiveComps["gates"] = true

	// Bump the on-disk manifest. After reload, the in-memory Discovered
	// should reflect the new version.
	bumped := "name: reload-me\nversion: 2.0.0\ntransport: stdio\nbinary: bin/reload-me\ncomponents:\n  gates:\n    enabled: true\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(bumped), 0644); err != nil {
		t.Fatalf("rewrite manifest: %v", err)
	}

	result, err := pm.ReloadPlugin("reload-me")
	if err != nil {
		t.Fatalf("ReloadPlugin: %v", err)
	}
	if result.NewVersion != "2.0.0" {
		t.Errorf("NewVersion = %q, want %q", result.NewVersion, "2.0.0")
	}
	wantPrev := []string{"gates"}
	got := append([]string(nil), result.PreviouslyActiveComps...)
	sort.Strings(got)
	if len(got) != len(wantPrev) || got[0] != wantPrev[0] {
		t.Errorf("PreviouslyActiveComps = %v, want %v", got, wantPrev)
	}

	// The reloaded plugin must report the new version on its manifest.
	mpAfter, ok := pm.GetPlugin("reload-me")
	if !ok {
		t.Fatal("plugin missing after reload")
	}
	if mpAfter.Discovered.Manifest.Version != "2.0.0" {
		t.Errorf("post-reload Version = %q, want %q",
			mpAfter.Discovered.Manifest.Version, "2.0.0")
	}
}

func TestReloadPlugin_RejectsRename(t *testing.T) {
	dir := writePluginYAML(t, "original", "1.0.0", "bin/original")

	pm := NewPluginManager()
	dp := DiscoveredPlugin{
		Manifest: &Manifest{
			Name:      "original",
			Version:   "1.0.0",
			Transport: "stdio",
			Binary:    "bin/original",
			Components: NewComponentMap(map[string]*Component{
				"gates": &Component{Enabled: true},
			}),
		},
		Dir:    dir,
		Source: SourceUser,
	}
	if err := pm.Load([]DiscoveredPlugin{dp}); err != nil {
		t.Fatalf("Load: %v", err)
	}

	// Rewrite manifest with a DIFFERENT name. Reload must refuse this so
	// callers don't silently start orchestrating a different plugin.
	renamed := "name: renamed\nversion: 1.0.1\ntransport: stdio\nbinary: bin/original\ncomponents:\n  gates:\n    enabled: true\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(renamed), 0644); err != nil {
		t.Fatalf("rewrite manifest: %v", err)
	}

	_, err := pm.ReloadPlugin("original")
	if err == nil {
		t.Fatal("expected error for rename")
	}
	if !strings.Contains(err.Error(), "rename") {
		t.Errorf("error should mention rename, got: %v", err)
	}
}

func TestReloadPlugin_PreservesEnvAndBlockedEnv(t *testing.T) {
	dir := writePluginYAML(t, "env-plugin", "1.0.0", "bin/env-plugin")

	pm := NewPluginManager()
	dp := DiscoveredPlugin{
		Manifest: &Manifest{
			Name:      "env-plugin",
			Version:   "1.0.0",
			Transport: "stdio",
			Binary:    "bin/env-plugin",
			Components: NewComponentMap(map[string]*Component{
				"gates": &Component{Enabled: true},
			}),
		},
		Dir:        dir,
		Source:     SourceUser,
		Env:        map[string]string{"WEFT_FOO": "bar"},
		BlockedEnv: []string{"WEFT_API_TOKEN"},
	}
	if err := pm.Load([]DiscoveredPlugin{dp}); err != nil {
		t.Fatalf("Load: %v", err)
	}

	if _, err := pm.ReloadPlugin("env-plugin"); err != nil {
		t.Fatalf("ReloadPlugin: %v", err)
	}

	mp, ok := pm.GetPlugin("env-plugin")
	if !ok {
		t.Fatal("plugin missing after reload")
	}
	if got := mp.Discovered.Env["WEFT_FOO"]; got != "bar" {
		t.Errorf("Env[WEFT_FOO] = %q, want %q", got, "bar")
	}
	blocked := false
	for _, k := range mp.Discovered.BlockedEnv {
		if k == "WEFT_API_TOKEN" {
			blocked = true
			break
		}
	}
	if !blocked {
		t.Errorf("BlockedEnv missing WEFT_API_TOKEN: %v", mp.Discovered.BlockedEnv)
	}
}

func TestReloadPlugin_ManifestRemovedErrors(t *testing.T) {
	dir := writePluginYAML(t, "vanishing", "1.0.0", "bin/vanishing")

	pm := NewPluginManager()
	dp := DiscoveredPlugin{
		Manifest: &Manifest{
			Name:      "vanishing",
			Version:   "1.0.0",
			Transport: "stdio",
			Binary:    "bin/vanishing",
			Components: NewComponentMap(map[string]*Component{
				"gates": &Component{Enabled: true},
			}),
		},
		Dir:    dir,
		Source: SourceUser,
	}
	if err := pm.Load([]DiscoveredPlugin{dp}); err != nil {
		t.Fatalf("Load: %v", err)
	}

	// Delete the manifest before reload. The reload primitive must surface
	// this rather than silently leave the plugin half-torn-down.
	if err := os.Remove(filepath.Join(dir, "plugin.yaml")); err != nil {
		t.Fatalf("remove manifest: %v", err)
	}

	_, err := pm.ReloadPlugin("vanishing")
	if err == nil {
		t.Fatal("expected error when manifest is missing")
	}
}

func TestReloadPlugin_LoginName(t *testing.T) {
	t.Setenv(envModeVar, "enforce")
	t.Setenv("USER", "first")
	t.Setenv("LOGNAME", "second")
	dir := loginProbe(t)
	path := filepath.Join(dir, "plugin.yaml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dp, err := rediscoverFromDir(dir, SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	pm := startLoginProbe(t, *dp)
	observeLogin(t, dir, "absent", "absent")
	for _, on := range []bool{true, false} {
		data := original
		if on {
			data = append(data, []byte("consumes_login_name: true\n")...)
		}
		// #nosec G703 -- test helper: path is rooted at a t.TempDir().
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := pm.ReloadPlugin("login-probe"); err != nil {
			t.Fatal(err)
		}
		if on {
			observeLogin(t, dir, "first", "second")
		} else {
			observeLogin(t, dir, "absent", "absent")
		}
	}
}
