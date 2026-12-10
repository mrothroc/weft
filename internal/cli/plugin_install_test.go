package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func TestPluginInstallFromRegistry(t *testing.T) {
	skipIfNoListener(t)
	const manifestYAML = `name: test-remote
version: 1.0.0
transport: stdio
binary: ./bin/test
components:
  gates:
    enabled: true
`
	archiveData, checksum := buildTestArchive(t, map[string]string{
		"plugin.yaml": manifestYAML,
		"bin/test":    "#!/bin/sh\necho hello",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/index.json") || r.URL.Path == "/":
			index := coreplugin.RegistryIndex{
				Plugins: []coreplugin.RegistryEntry{
					{
						Name:        "test-remote",
						Version:     "1.0.0",
						Description: "Test remote plugin",
						Platforms: map[string]coreplugin.PlatformDownload{
							runtime.GOOS + "/" + runtime.GOARCH: {URL: "http://" + r.Host + "/test-remote-1.0.0.tar.gz", SHA256: checksum},
						},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(index)
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			w.Write(archiveData)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	pluginsDir := t.TempDir()

	err := installFromRegistry("test-remote", pluginsDir, srv.URL, "", false)
	if err != nil {
		t.Fatalf("installFromRegistry: %v", err)
	}

	// Verify installed.
	data, err := os.ReadFile(filepath.Join(pluginsDir, "test-remote", "plugin.yaml"))
	if err != nil {
		t.Fatalf("reading installed manifest: %v", err)
	}
	m, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatalf("parsing installed manifest: %v", err)
	}
	if m.Name != "test-remote" {
		t.Errorf("name = %q, want %q", m.Name, "test-remote")
	}
	if m.Version != "1.0.0" {
		t.Errorf("version = %q, want %q", m.Version, "1.0.0")
	}
}

func TestReadInstalledComponents_JSONFirst(t *testing.T) {
	pluginDir := t.TempDir()
	manifestJSON := `{"name":"json-plugin","version":"1.0.0","entry_point":"bin/json-plugin","components":{"storage":{"enabled":true}}}`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestYAML := `name: json-plugin
version: 1.0.0
transport: http
endpoint: https://example.com
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifestYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	components := readInstalledComponents(pluginDir)
	if len(components) != 1 || components[0] != "storage" {
		t.Fatalf("components = %v, want [storage] from plugin.json", components)
	}
}

func TestPluginInstallFromRegistry_VersionPin(t *testing.T) {
	skipIfNoListener(t)
	const manifestV1 = `name: versioned-plugin
version: 1.0.0
transport: stdio
binary: ./bin/test
components:
  gates:
    enabled: true
`
	const manifestV2 = `name: versioned-plugin
version: 2.0.0
transport: stdio
binary: ./bin/test
components:
  gates:
    enabled: true
`
	archiveV1, checksumV1 := buildTestArchive(t, map[string]string{
		"plugin.yaml": manifestV1,
		"bin/test":    "#!/bin/sh\necho v1",
	})
	archiveV2, checksumV2 := buildTestArchive(t, map[string]string{
		"plugin.yaml": manifestV2,
		"bin/test":    "#!/bin/sh\necho v2",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/index.json") || r.URL.Path == "/":
			index := coreplugin.RegistryIndex{
				Plugins: []coreplugin.RegistryEntry{
					{
						Name:        "versioned-plugin",
						Version:     "1.0.0",
						Description: "Version 1",
						Platforms: map[string]coreplugin.PlatformDownload{
							runtime.GOOS + "/" + runtime.GOARCH: {URL: "http://" + r.Host + "/versioned-plugin-1.0.0.tar.gz", SHA256: checksumV1},
						},
					},
					{
						Name:        "versioned-plugin",
						Version:     "2.0.0",
						Description: "Version 2",
						Platforms: map[string]coreplugin.PlatformDownload{
							runtime.GOOS + "/" + runtime.GOARCH: {URL: "http://" + r.Host + "/versioned-plugin-2.0.0.tar.gz", SHA256: checksumV2},
						},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(index)
		case strings.Contains(r.URL.Path, "1.0.0"):
			w.Write(archiveV1)
		case strings.Contains(r.URL.Path, "2.0.0"):
			w.Write(archiveV2)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	pluginsDir := t.TempDir()

	// Install with version pin: versioned-plugin@1.0.0
	err := installFromRegistry("versioned-plugin@1.0.0", pluginsDir, srv.URL, "", false)
	if err != nil {
		t.Fatalf("installFromRegistry with version pin: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(pluginsDir, "versioned-plugin", "plugin.yaml"))
	if err != nil {
		t.Fatalf("reading installed manifest: %v", err)
	}
	m, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatalf("parsing installed manifest: %v", err)
	}
	if m.Version != "1.0.0" {
		t.Errorf("version = %q, want %q (should have installed pinned version)", m.Version, "1.0.0")
	}
}

func TestPluginInstallFromRegistry_VersionNotFound(t *testing.T) {
	skipIfNoListener(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := coreplugin.RegistryIndex{
			Plugins: []coreplugin.RegistryEntry{
				{Name: "my-plugin", Version: "1.0.0"},
			},
		}
		json.NewEncoder(w).Encode(index)
	}))
	defer srv.Close()

	err := installFromRegistry("my-plugin@9.9.9", t.TempDir(), srv.URL, "", false)
	if err == nil {
		t.Fatal("expected error for version not found")
	}
	if !strings.Contains(err.Error(), "not found in registry") {
		t.Errorf("error should mention not found, got: %v", err)
	}
}

func TestPluginInstallFromRegistry_NotInRegistry(t *testing.T) {
	skipIfNoListener(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := coreplugin.RegistryIndex{Plugins: nil}
		json.NewEncoder(w).Encode(index)
	}))
	defer srv.Close()

	err := installFromRegistry("nonexistent", t.TempDir(), srv.URL, "", false)
	if err == nil {
		t.Fatal("expected error for plugin not in registry")
	}
	if !strings.Contains(err.Error(), "not found in registry") {
		t.Errorf("error should mention not found, got: %v", err)
	}
}

func TestPluginInstallLocalPath(t *testing.T) {
	// Test the isLocalPath helper.
	if !isLocalPath("./some-plugin") {
		t.Error("expected ./some-plugin to be detected as local path")
	}
	if !isLocalPath("/absolute/path") {
		t.Error("expected /absolute/path to be detected as local path")
	}
	// A plain name without path separator should not be local (unless it's an existing dir).
	if isLocalPath("example-cloud") {
		t.Error("expected example-cloud to NOT be detected as local path")
	}
}

func TestPluginInstallFromLocal(t *testing.T) {
	srcDir := t.TempDir()
	manifest := `name: local-plugin
version: 2.0.0
transport: http
endpoint: https://example.com
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	if err := installFromLocal(srcDir, pluginsDir, false, false); err != nil {
		t.Fatalf("installFromLocal: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(pluginsDir, "local-plugin", "plugin.yaml"))
	if err != nil {
		t.Fatalf("reading installed manifest: %v", err)
	}
	if !strings.Contains(string(data), "local-plugin") {
		t.Error("manifest content mismatch")
	}
}

func TestPluginInstallFromLocal_PrefersPluginJSON(t *testing.T) {
	srcDir := t.TempDir()
	jsonManifest := `{
		"name": "json-local-plugin",
		"version": "2.1.0",
		"transport": "stdio",
		"entry_point": "json-plugin-bin",
		"components": {
			"gates": { "enabled": true }
		}
	}`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), []byte(jsonManifest), 0644); err != nil {
		t.Fatal(err)
	}
	yamlManifest := `name: yaml-local-plugin
version: 1.0.0
transport: stdio
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(yamlManifest), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	if err := installFromLocal(srcDir, pluginsDir, false, false); err != nil {
		t.Fatalf("installFromLocal: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(pluginsDir, "json-local-plugin", "plugin.json"))
	if err != nil {
		t.Fatalf("reading installed package manifest: %v", err)
	}
	if !strings.Contains(string(data), "json-local-plugin") {
		t.Error("package manifest content mismatch")
	}
}

func TestPluginInstallFromLocal_HydratesPackageManifestSchemaPaths(t *testing.T) {
	repoDir := t.TempDir()
	srcDir := filepath.Join(repoDir, "cmd", "example-cloud")
	schemaPath := filepath.Join(srcDir, "tools", "schemas", "tasks.schema.json")
	if err := os.MkdirAll(filepath.Dir(schemaPath), 0755); err != nil {
		t.Fatal(err)
	}
	const schema = `{"type":"object","properties":{"action":{"type":"string"}}}`
	if err := os.WriteFile(schemaPath, []byte(schema), 0644); err != nil {
		t.Fatal(err)
	}
	jsonManifest := `{
		"name": "schema-local-plugin",
		"version": "1.0.0",
		"transport": "stdio",
		"entry_point": "schema-plugin-bin",
		"bundle": {
			"tools": [{
				"name": "tasks",
				"schema_path": "cmd/example-cloud/tools/schemas/tasks.schema.json"
			}]
		}
	}`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), []byte(jsonManifest), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	if err := installFromLocal(srcDir, pluginsDir, false, false); err != nil {
		t.Fatalf("installFromLocal: %v", err)
	}

	installedSchema := filepath.Join(pluginsDir, "schema-local-plugin", "cmd", "example-cloud", "tools", "schemas", "tasks.schema.json")
	data, err := os.ReadFile(installedSchema)
	if err != nil {
		t.Fatalf("reading hydrated schema: %v", err)
	}
	if string(data) != schema {
		t.Fatalf("hydrated schema = %s, want %s", data, schema)
	}
}

func TestHydrateLocalPackageInstall_RejectsEscapingSchemaPath(t *testing.T) {
	root := t.TempDir()
	installDir := filepath.Join(root, "install")
	sourcePath := filepath.Join(root, "src")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sourcePath, 0o755); err != nil {
		t.Fatal(err)
	}
	pm := &plugin.PackageManifest{Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{Name: "evil", SchemaPath: "../../escape.json"}}}}
	err := hydrateLocalPackageInstall(sourcePath, installDir, pm)
	if err == nil || !strings.Contains(err.Error(), "escapes the install directory") {
		t.Fatalf("expected escapes-install-directory error, got %v", err)
	}
	// nothing was written outside installDir
	if _, statErr := os.Stat(filepath.Join(root, "..", "escape.json")); statErr == nil {
		t.Fatal("escaping schema_path wrote a file outside installDir")
	}
}

func TestFindLocalInstallAsset_RejectsAncestorOutsideSource(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "plugin")
	if err := os.MkdirAll(sourcePath, 0o755); err != nil {
		t.Fatal(err)
	}
	// schema present ONLY in an ancestor (root), not under sourcePath
	if err := os.WriteFile(filepath.Join(root, "only-in-ancestor.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := findLocalInstallAsset(sourcePath, "only-in-ancestor.json"); err == nil {
		t.Fatal("findLocalInstallAsset used a schema outside sourcePath (ancestor)")
	}
}

func TestFindLocalInstallAsset_AllowsRepoRootRelativeWithinSource(t *testing.T) {
	repoDir := t.TempDir()
	sourcePath := filepath.Join(repoDir, "cmd", "example-cloud")
	schemaAbs := filepath.Join(sourcePath, "tools", "schemas", "tasks.schema.json")
	if err := os.MkdirAll(filepath.Dir(schemaAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(schemaAbs, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := findLocalInstallAsset(sourcePath, "cmd/example-cloud/tools/schemas/tasks.schema.json")
	if err != nil {
		t.Fatalf("legit repo-root-relative schema_path should resolve: %v", err)
	}
	if got != schemaAbs {
		t.Fatalf("got %q, want %q", got, schemaAbs)
	}
}

func TestPluginInstallFromLocal_AlreadyExists(t *testing.T) {
	srcDir := t.TempDir()
	manifest := `name: existing-plugin
version: 1.0.0
transport: http
endpoint: https://example.com
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()

	// First install succeeds.
	if err := installFromLocal(srcDir, pluginsDir, false, false); err != nil {
		t.Fatalf("first installFromLocal: %v", err)
	}

	// Second install without force should fail.
	err := installFromLocal(srcDir, pluginsDir, false, false)
	if err == nil {
		t.Fatal("expected error when plugin already installed without --force")
	}
	if !strings.Contains(err.Error(), "already installed") {
		t.Errorf("error should mention already installed, got: %v", err)
	}

	// With force should succeed.
	if err := installFromLocal(srcDir, pluginsDir, true, false); err != nil {
		t.Fatalf("installFromLocal with force: %v", err)
	}
}

func TestPluginInstallParseNameVersion(t *testing.T) {
	tests := []struct {
		input       string
		wantName    string
		wantVersion string
	}{
		{"my-plugin", "my-plugin", ""},
		{"my-plugin@1.0.0", "my-plugin", "1.0.0"},
		{"my-plugin@2.0.0-rc1", "my-plugin", "2.0.0-rc1"},
		{"@invalid", "@invalid", ""}, // @ at position 0 is not split
	}
	for _, tt := range tests {
		name, version := coreplugin.ParseNameVersion(tt.input)
		if name != tt.wantName || version != tt.wantVersion {
			t.Errorf("ParseNameVersion(%q) = (%q, %q), want (%q, %q)",
				tt.input, name, version, tt.wantName, tt.wantVersion)
		}
	}
}

func TestPluginInstallRegistryFetcher(t *testing.T) {
	skipIfNoListener(t)
	index := coreplugin.RegistryIndex{
		Plugins: []coreplugin.RegistryEntry{
			{Name: "test-plugin", Version: "1.0.0"},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(index)
	}))
	defer srv.Close()

	fetcher := NewRegistryFetcher(srv.URL)
	if fetcher.URL() != srv.URL {
		t.Errorf("URL = %q, want %q", fetcher.URL(), srv.URL)
	}

	got, err := fetcher.FetchIndex()
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}
	if len(got.Plugins) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(got.Plugins))
	}
	if got.Plugins[0].Name != "test-plugin" {
		t.Errorf("name = %q, want %q", got.Plugins[0].Name, "test-plugin")
	}
}

func TestPluginInstallLookupPlugin(t *testing.T) {
	index := &coreplugin.RegistryIndex{
		Plugins: []coreplugin.RegistryEntry{
			{Name: "plugin-a", Version: "1.0.0"},
			{Name: "plugin-a", Version: "2.0.0"},
			{Name: "plugin-b", Version: "1.0.0"},
		},
	}

	// Lookup without version returns first match.
	entry := LookupPlugin(index, "plugin-a", "")
	if entry == nil {
		t.Fatal("expected to find plugin-a")
	}
	if entry.Version != "1.0.0" {
		t.Errorf("version = %q, want %q", entry.Version, "1.0.0")
	}

	// Lookup with version.
	entry = LookupPlugin(index, "plugin-a", "2.0.0")
	if entry == nil {
		t.Fatal("expected to find plugin-a@2.0.0")
	}
	if entry.Version != "2.0.0" {
		t.Errorf("version = %q, want %q", entry.Version, "2.0.0")
	}

	// Lookup nonexistent version.
	entry = LookupPlugin(index, "plugin-a", "9.9.9")
	if entry != nil {
		t.Error("expected nil for nonexistent version")
	}

	// Lookup nonexistent name.
	entry = LookupPlugin(index, "plugin-c", "")
	if entry != nil {
		t.Error("expected nil for nonexistent plugin")
	}
}
