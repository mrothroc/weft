//go:build integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

const testPluginName = "test-lifecycle-plugin"
const testPluginVersion = "0.1.0"

// buildPluginJSON creates a valid plugin.json manifest for the test plugin.
func buildPluginJSON(t *testing.T) []byte {
	t.Helper()
	pm := map[string]any{
		"name":        testPluginName,
		"version":     testPluginVersion,
		"description": "Integration test plugin for lifecycle verification",
		"transport":   "stdio",
		// binary is required by ParseManifest (the Install path's manifest
		// validator) for stdio transport; entry_point/platforms feed the
		// separate ParsePackageManifest/SelectPlatformBinary resolution path.
		"binary":      "bin/test-plugin",
		"entry_point": "bin/test-plugin",
		"platforms": map[string]any{
			runtime.GOOS + "/" + runtime.GOARCH: map[string]any{
				"binary_path": "bin/test-plugin",
			},
		},
		"components": map[string]any{
			"gates": map[string]any{
				"enabled": true,
			},
		},
	}
	data, err := json.MarshalIndent(pm, "", "  ")
	if err != nil {
		t.Fatalf("marshalling plugin.json: %v", err)
	}
	return data
}

// buildPluginYAML creates a valid plugin.yaml manifest required by the Install function.
func buildPluginYAML() []byte {
	return []byte(fmt.Sprintf(`name: %s
version: %s
description: Integration test plugin for lifecycle verification
transport: stdio
binary: bin/test-plugin
components:
  gates:
    enabled: true
`, testPluginName, testPluginVersion))
}

// buildTestBinary returns a shell script that responds with init_response JSON.
func buildTestBinary() []byte {
	return []byte(`#!/bin/sh
echo '{"type":"init_response","name":"test-lifecycle-plugin","version":"0.1.0","components":["gates"],"protocol_version":"1.0"}'
`)
}

// buildPluginArchive creates an in-memory tar.gz containing plugin.json,
// plugin.yaml, and bin/test-plugin.
func buildPluginArchive(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	files := []struct {
		name string
		data []byte
		mode int64
	}{
		{"plugin.json", buildPluginJSON(t), 0644},
		{"plugin.yaml", buildPluginYAML(), 0644},
		{"bin/test-plugin", buildTestBinary(), 0755},
	}

	for _, f := range files {
		hdr := &tar.Header{
			Name: f.name,
			Size: int64(len(f.data)),
			Mode: f.mode,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("writing tar header for %s: %v", f.name, err)
		}
		if _, err := tw.Write(f.data); err != nil {
			t.Fatalf("writing tar data for %s: %v", f.name, err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("closing tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("closing gzip writer: %v", err)
	}

	return buf.Bytes()
}

func TestPluginLifecycle(t *testing.T) {
	archive := buildPluginArchive(t)

	// Compute checksum for the archive.
	hasher := sha256.New()
	hasher.Write(archive)
	checksum := hex.EncodeToString(hasher.Sum(nil))

	// Set up mock download server serving the tar.gz archive.
	downloadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		w.Write(archive)
	}))
	t.Cleanup(downloadServer.Close)

	// Build registry index with the test plugin entry.
	registryIndex := coreplugin.RegistryIndex{
		Plugins: []coreplugin.RegistryEntry{
			{
				Name:        testPluginName,
				Version:     testPluginVersion,
				Description: "Integration test plugin for lifecycle verification",
				Platforms: map[string]coreplugin.PlatformDownload{
					runtime.GOOS + "/" + runtime.GOARCH: {URL: downloadServer.URL + "/test-lifecycle-plugin-0.1.0.tar.gz", SHA256: checksum},
				},
			},
		},
	}

	indexData, err := json.Marshal(registryIndex)
	if err != nil {
		t.Fatalf("marshalling registry index: %v", err)
	}

	// Set up mock registry server serving index.json.
	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(indexData)
	}))
	t.Cleanup(registryServer.Close)

	// Create temp directory structure for plugins.
	projectRoot := t.TempDir()
	pluginsDir := filepath.Join(projectRoot, ".weft", "plugins")
	if err := os.MkdirAll(pluginsDir, 0755); err != nil {
		t.Fatalf("creating plugins dir: %v", err)
	}

	// --- Step 1: Search ---
	t.Run("search", func(t *testing.T) {
		rc := coreplugin.NewRegistryClient(registryServer.URL)
		index, err := rc.FetchIndex()
		if err != nil {
			t.Fatalf("FetchIndex failed: %v", err)
		}

		if len(index.Plugins) == 0 {
			t.Fatal("expected at least one plugin in index, got none")
		}

		entry := index.Lookup(testPluginName)
		if entry == nil {
			t.Fatalf("plugin %q not found in index", testPluginName)
		}
		if entry.Version != testPluginVersion {
			t.Errorf("expected version %q, got %q", testPluginVersion, entry.Version)
		}
		artifact, err := entry.ResolveArtifact(runtime.GOOS, runtime.GOARCH)
		if err != nil {
			t.Fatalf("ResolveArtifact failed: %v", err)
		}
		if artifact.SHA256 != checksum {
			t.Errorf("expected checksum %q, got %q", checksum, artifact.SHA256)
		}
	})

	// --- Step 2: Install ---
	t.Run("install", func(t *testing.T) {
		rc := coreplugin.NewRegistryClient(registryServer.URL)
		index, err := rc.FetchIndex()
		if err != nil {
			t.Fatalf("FetchIndex failed: %v", err)
		}

		entry := index.Lookup(testPluginName)
		if entry == nil {
			t.Fatalf("plugin %q not found in index", testPluginName)
		}

		if err := coreplugin.Install(entry, pluginsDir, nil); err != nil {
			t.Fatalf("Install failed: %v", err)
		}

		// Verify plugin directory was created.
		pluginDir := filepath.Join(pluginsDir, testPluginName)
		info, err := os.Stat(pluginDir)
		if err != nil {
			t.Fatalf("plugin directory not found: %v", err)
		}
		if !info.IsDir() {
			t.Fatal("expected plugin path to be a directory")
		}

		// Verify plugin.yaml was extracted.
		yamlPath := filepath.Join(pluginDir, "plugin.yaml")
		if _, err := os.Stat(yamlPath); err != nil {
			t.Fatalf("plugin.yaml not found after install: %v", err)
		}

		// Verify plugin.json was extracted.
		jsonPath := filepath.Join(pluginDir, "plugin.json")
		if _, err := os.Stat(jsonPath); err != nil {
			t.Fatalf("plugin.json not found after install: %v", err)
		}

		// Verify binary was extracted and is executable.
		binaryPath := filepath.Join(pluginDir, "bin", "test-plugin")
		bInfo, err := os.Stat(binaryPath)
		if err != nil {
			t.Fatalf("binary not found after install: %v", err)
		}
		if bInfo.Mode()&0111 == 0 {
			t.Error("binary is not executable")
		}
	})

	// --- Step 3: Discover ---
	t.Run("discover", func(t *testing.T) {
		discovered, err := plugin.Discover(projectRoot, true)
		if err != nil {
			t.Fatalf("Discover failed: %v", err)
		}

		var found *plugin.DiscoveredPlugin
		for i := range discovered {
			if discovered[i].Manifest.Name == testPluginName {
				found = &discovered[i]
				break
			}
		}

		if found == nil {
			t.Fatalf("plugin %q not found in discovery results (found %d plugins)", testPluginName, len(discovered))
		}

		if found.Manifest.Version != testPluginVersion {
			t.Errorf("expected version %q, got %q", testPluginVersion, found.Manifest.Version)
		}
		if found.Manifest.Transport != "stdio" {
			t.Errorf("expected transport 'stdio', got %q", found.Manifest.Transport)
		}
		if gates := found.Manifest.Components.Get("gates"); gates == nil || !gates.Enabled {
			t.Error("expected gates component to be enabled")
		}

		// Since plugin.json has platforms, discovery should prefer plugin.json and
		// populate the PackageJSON field.
		if found.PackageJSON == nil {
			t.Error("expected PackageJSON to be populated for plugin.json-based discovery")
		}

		expectedDir := filepath.Join(pluginsDir, testPluginName)
		absExpected, _ := filepath.Abs(expectedDir)
		if found.Dir != absExpected {
			t.Errorf("expected dir %q, got %q", absExpected, found.Dir)
		}
	})

	// --- Step 4: Execute ---
	t.Run("execute", func(t *testing.T) {
		binaryPath := filepath.Join(pluginsDir, testPluginName, "bin", "test-plugin")

		cmd := exec.Command("sh", binaryPath)
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("executing test binary: %v", err)
		}

		var initResp struct {
			Type            string   `json:"type"`
			Name            string   `json:"name"`
			Version         string   `json:"version"`
			Components      []string `json:"components"`
			ProtocolVersion string   `json:"protocol_version"`
		}
		if err := json.Unmarshal(output, &initResp); err != nil {
			t.Fatalf("parsing init response: %v (output: %s)", err, string(output))
		}

		if initResp.Type != "init_response" {
			t.Errorf("expected type 'init_response', got %q", initResp.Type)
		}
		if initResp.Name != testPluginName {
			t.Errorf("expected name %q, got %q", testPluginName, initResp.Name)
		}
		if initResp.Version != testPluginVersion {
			t.Errorf("expected version %q, got %q", testPluginVersion, initResp.Version)
		}
		if initResp.ProtocolVersion != "1.0" {
			t.Errorf("expected protocol_version '1.0', got %q", initResp.ProtocolVersion)
		}
		if len(initResp.Components) != 1 || initResp.Components[0] != "gates" {
			t.Errorf("expected components [gates], got %v", initResp.Components)
		}
	})

	// --- Step 5: Platform binary resolution ---
	t.Run("platform-binary-resolution", func(t *testing.T) {
		pluginDir := filepath.Join(pluginsDir, testPluginName)
		jsonData, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
		if err != nil {
			t.Fatalf("reading plugin.json: %v", err)
		}

		pm, err := plugin.ParsePackageManifest(jsonData)
		if err != nil {
			t.Fatalf("parsing package manifest: %v", err)
		}

		binaryPath, err := plugin.SelectPlatformBinary(pm)
		if err != nil {
			t.Fatalf("SelectPlatformBinary failed: %v", err)
		}

		if binaryPath != "bin/test-plugin" {
			t.Errorf("expected binary path 'bin/test-plugin', got %q", binaryPath)
		}

		// Verify the resolved binary actually exists on disk.
		fullPath := filepath.Join(pluginDir, binaryPath)
		if _, err := os.Stat(fullPath); err != nil {
			t.Errorf("resolved binary does not exist at %s: %v", fullPath, err)
		}
	})

	// --- Step 6: Remove ---
	t.Run("remove", func(t *testing.T) {
		err := coreplugin.Uninstall(testPluginName, pluginsDir)
		if err != nil {
			t.Fatalf("Uninstall failed: %v", err)
		}

		pluginDir := filepath.Join(pluginsDir, testPluginName)
		if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
			t.Errorf("expected plugin directory to be removed, but it still exists at %s", pluginDir)
		}

		// Verify the plugin no longer appears in discovery.
		discovered, err := plugin.Discover(projectRoot, true)
		if err != nil {
			t.Fatalf("Discover after removal failed: %v", err)
		}
		for _, dp := range discovered {
			if dp.Manifest.Name == testPluginName {
				t.Errorf("plugin %q still appears in discovery after removal", testPluginName)
			}
		}
	})
}
