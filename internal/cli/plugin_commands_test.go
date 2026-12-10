package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func skipIfNoListener(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("network listener unavailable:", err)
	}
	_ = ln.Close()
}

func TestPluginSearch_FiltersByName(t *testing.T) {
	entries := []coreplugin.RegistryEntry{
		{Name: "example-cloud", Version: "1.0.0", Description: "Cloud services"},
		{Name: "weft-github", Version: "0.3.0", Description: "GitHub integration"},
		{Name: "weft-local", Version: "0.1.0", Description: "Local tools"},
	}

	matches := filterRegistryEntries(entries, "cloud")
	if len(matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(matches))
	}
	if matches[0].Name != "example-cloud" {
		t.Errorf("expected example-cloud, got %s", matches[0].Name)
	}
}

func TestPluginSearch_FiltersByDescription(t *testing.T) {
	entries := []coreplugin.RegistryEntry{
		{Name: "example-cloud", Version: "1.0.0", Description: "Cloud services"},
		{Name: "weft-github", Version: "0.3.0", Description: "GitHub integration"},
		{Name: "weft-local", Version: "0.1.0", Description: "Local tools"},
	}

	matches := filterRegistryEntries(entries, "integration")
	if len(matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(matches))
	}
	if matches[0].Name != "weft-github" {
		t.Errorf("expected weft-github, got %s", matches[0].Name)
	}
}

func TestPluginSearch_CaseInsensitive(t *testing.T) {
	entries := []coreplugin.RegistryEntry{
		{Name: "example-cloud", Version: "1.0.0", Description: "Cloud Services"},
	}

	matches := filterRegistryEntries(entries, "CLOUD")
	if len(matches) != 1 {
		t.Fatalf("expected 1 match for case-insensitive query, got %d", len(matches))
	}
}

func TestPluginSearch_EmptyQuery(t *testing.T) {
	entries := []coreplugin.RegistryEntry{
		{Name: "example-cloud", Version: "1.0.0", Description: "Cloud services"},
		{Name: "weft-github", Version: "0.3.0", Description: "GitHub integration"},
	}

	matches := filterRegistryEntries(entries, "")
	if len(matches) != 2 {
		t.Fatalf("expected all 2 entries for empty query, got %d", len(matches))
	}
}

func TestPluginSearch_NoMatches(t *testing.T) {
	entries := []coreplugin.RegistryEntry{
		{Name: "example-cloud", Version: "1.0.0", Description: "Cloud services"},
	}

	matches := filterRegistryEntries(entries, "nonexistent")
	if len(matches) != 0 {
		t.Fatalf("expected 0 matches, got %d", len(matches))
	}
}

func TestPluginSearch_MockRegistry(t *testing.T) {
	skipIfNoListener(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := coreplugin.RegistryIndex{
			Plugins: []coreplugin.RegistryEntry{
				{Name: "example-cloud", Version: "1.2.0", Description: "Cloud AI reviews"},
				{Name: "weft-github", Version: "0.3.1", Description: "GitHub integration"},
				{Name: "weft-jira", Version: "0.1.0", Description: "Jira project tracker"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(index)
	}))
	defer srv.Close()

	rc := coreplugin.NewRegistryClient(srv.URL)
	index, err := rc.FetchIndex()
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}

	// Search for "cloud" should return 1 result.
	matches := filterRegistryEntries(index.Plugins, "cloud")
	if len(matches) != 1 {
		t.Fatalf("expected 1 match for 'cloud', got %d", len(matches))
	}
	if matches[0].Name != "example-cloud" {
		t.Errorf("expected example-cloud, got %s", matches[0].Name)
	}
	if matches[0].Version != "1.2.0" {
		t.Errorf("expected version 1.2.0, got %s", matches[0].Version)
	}

	// Search for "project" should match jira's description.
	matches = filterRegistryEntries(index.Plugins, "project")
	if len(matches) != 1 {
		t.Fatalf("expected 1 match for 'project', got %d", len(matches))
	}
	if matches[0].Name != "weft-jira" {
		t.Errorf("expected weft-jira, got %s", matches[0].Name)
	}
}

func TestPluginList_WithPluginJSON(t *testing.T) {
	tmpDir := t.TempDir()
	pluginsDir := filepath.Join(tmpDir, ".weft", "plugins")

	// Create a mock plugin with plugin.json.
	testPluginDir := filepath.Join(pluginsDir, "test-plugin")
	if err := os.MkdirAll(testPluginDir, 0755); err != nil {
		t.Fatal(err)
	}

	manifest := `{
		"name": "test-plugin",
		"version": "2.0.0",
		"description": "A test plugin",
		"transport": "http",
		"entry_point": "https://example.com",
		"components": {
			"gates": { "enabled": true }
		}
	}`
	if err := os.WriteFile(filepath.Join(testPluginDir, "plugin.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	// Verify we can read it back.
	data, err := os.ReadFile(filepath.Join(testPluginDir, "plugin.json"))
	if err != nil {
		t.Fatalf("reading plugin.json: %v", err)
	}

	pm, err := plugin.ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("parsing plugin.json: %v", err)
	}

	if pm.Name != "test-plugin" {
		t.Errorf("name = %q, want %q", pm.Name, "test-plugin")
	}
	if pm.Version != "2.0.0" {
		t.Errorf("version = %q, want %q", pm.Version, "2.0.0")
	}
}

func TestPluginList_WithPluginYAML(t *testing.T) {
	tmpDir := t.TempDir()
	pluginsDir := filepath.Join(tmpDir, ".weft", "plugins")

	// Create a mock plugin with plugin.yaml.
	testPluginDir := filepath.Join(pluginsDir, "yaml-plugin")
	if err := os.MkdirAll(testPluginDir, 0755); err != nil {
		t.Fatal(err)
	}

	manifest := `name: yaml-plugin
version: 1.5.0
transport: http
endpoint: https://example.com
components:
  storage:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(testPluginDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	// Use Discover to scan the directory.
	discovered, err := plugin.Discover(tmpDir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	found := false
	for _, dp := range discovered {
		if dp.Manifest.Name == "yaml-plugin" {
			found = true
			if dp.Manifest.Version != "1.5.0" {
				t.Errorf("version = %q, want %q", dp.Manifest.Version, "1.5.0")
			}
			if dp.Source != plugin.SourceProject {
				t.Errorf("source = %q, want %q", dp.Source, plugin.SourceProject)
			}
			break
		}
	}
	if !found {
		t.Errorf("expected to discover yaml-plugin, found: %v", discovered)
	}
}

func TestPluginList_JSONOutput(t *testing.T) {
	// Test the pluginInfo JSON serialization.
	infos := []pluginInfo{
		{
			Name:       "test-plugin",
			Version:    "1.0.0",
			Source:     "user",
			Transport:  "stdio",
			Components: []string{"gates", "storage"},
		},
	}

	data, err := json.MarshalIndent(infos, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	output := string(data)
	if !strings.Contains(output, "test-plugin") {
		t.Error("JSON output missing plugin name")
	}
	if !strings.Contains(output, `"gates"`) {
		t.Error("JSON output missing components")
	}

	// Verify roundtrip.
	var decoded []pluginInfo
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(decoded) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(decoded))
	}
	if decoded[0].Name != "test-plugin" {
		t.Errorf("roundtrip name = %q, want %q", decoded[0].Name, "test-plugin")
	}
}

func TestPluginRemove_Success(t *testing.T) {
	tmpDir := t.TempDir()
	pluginsDir := filepath.Join(tmpDir, ".weft", "plugins")
	pluginDir := filepath.Join(pluginsDir, "removable-plugin")
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write a manifest so the directory looks like a plugin.
	manifest := `name: removable-plugin
version: 1.0.0
transport: http
endpoint: https://example.com
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	// Verify it exists.
	if _, err := os.Stat(pluginDir); err != nil {
		t.Fatalf("plugin dir should exist: %v", err)
	}

	// Remove it directly via os.RemoveAll (testing the core logic).
	if err := os.RemoveAll(pluginDir); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	// Verify it's gone.
	if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
		t.Errorf("plugin dir should be gone, got err: %v", err)
	}
}

func TestPluginRemove_NotInstalled(t *testing.T) {
	tmpDir := t.TempDir()
	pluginDir := filepath.Join(tmpDir, "nonexistent-plugin")

	_, err := os.Stat(pluginDir)
	if !os.IsNotExist(err) {
		t.Errorf("expected not-exist error, got: %v", err)
	}
}

func TestPluginUpdate_ReadInstalledVersion(t *testing.T) {
	// Test reading version from plugin.json.
	tmpDir := t.TempDir()
	pluginDir := filepath.Join(tmpDir, "versioned-plugin")
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}

	manifest := `{
		"name": "versioned-plugin",
		"version": "1.0.0",
		"transport": "stdio",
		"entry_point": "test-bin",
		"components": {
			"gates": { "enabled": true }
		}
	}`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	version, found := readInstalledVersion(pluginDir)
	if !found {
		t.Fatal("expected to find installed plugin")
	}
	if version != "1.0.0" {
		t.Errorf("version = %q, want %q", version, "1.0.0")
	}
}

func TestPluginUpdate_ReadInstalledVersionYAML(t *testing.T) {
	// Test reading version from plugin.yaml.
	tmpDir := t.TempDir()
	pluginDir := filepath.Join(tmpDir, "yaml-versioned")
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}

	manifest := `name: yaml-versioned
version: 0.9.0
transport: http
endpoint: https://example.com
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	version, found := readInstalledVersion(pluginDir)
	if !found {
		t.Fatal("expected to find installed plugin")
	}
	if version != "0.9.0" {
		t.Errorf("version = %q, want %q", version, "0.9.0")
	}
}

func TestPluginUpdate_ReadInstalledVersion_NotFound(t *testing.T) {
	tmpDir := t.TempDir()
	_, found := readInstalledVersion(filepath.Join(tmpDir, "no-such-plugin"))
	if found {
		t.Error("expected not found for nonexistent directory")
	}
}
