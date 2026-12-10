package plugin

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const testPluginManifest = `name: test-remote
version: 1.0.0
transport: stdio
binary: ./bin/test
components:
  gates:
    enabled: true
`

func skipIfNoListener(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("network listener unavailable:", err)
	}
	_ = ln.Close()
}

// createTestArchive builds a tar.gz in memory with the given files.
func createTestArchive(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()

	tmpFile, err := os.CreateTemp(t.TempDir(), "test-*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer tmpFile.Close()

	hasher := sha256.New()

	gzw := gzip.NewWriter(io.MultiWriter(tmpFile, hasher))
	tw := tar.NewWriter(gzw)

	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}

	checksum := hex.EncodeToString(hasher.Sum(nil))
	return data, checksum
}

// writeTarGz builds a tar.gz on disk from the given files and returns its path.
func writeTarGz(t *testing.T, files map[string]string) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "archive.tar.gz")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzw := gzip.NewWriter(f)
	tw := tar.NewWriter(gzw)
	for name, content := range files {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

type tarEntry struct {
	Name     string
	Content  string
	Typeflag byte
	Linkname string
}

func writeTarGzEntries(t *testing.T, entries []tarEntry) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "archive.tar.gz")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzw := gzip.NewWriter(f)
	tw := tar.NewWriter(gzw)
	for _, entry := range entries {
		typeflag := entry.Typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		size := int64(len(entry.Content))
		mode := int64(0o644)
		if typeflag == tar.TypeDir || typeflag == tar.TypeSymlink {
			size = 0
		}
		if typeflag == tar.TypeDir {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     entry.Name,
			Mode:     mode,
			Size:     size,
			Typeflag: typeflag,
			Linkname: entry.Linkname,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(entry.Content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func TestRegistryFetchIndex(t *testing.T) {
	skipIfNoListener(t)
	// Serve the index as raw JSON so the test exercises FetchIndex's decode path
	// (the concrete index type is defined once, in registry.go).
	index := map[string]any{
		"registry_version": "1.0",
		"plugins": []map[string]any{
			{
				"name":        "example-cloud",
				"version":     "0.1.0",
				"description": "Cloud plugin",
				"platforms": map[string]any{
					"linux/amd64": map[string]string{"url": "https://example.com/example-cloud.tar.gz", "sha256": "abc123"},
				},
			},
			{
				"name":    "weft-metrics",
				"version": "1.0.0",
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(index); err != nil {
			t.Errorf("encoding index: %v", err)
		}
	}))
	defer srv.Close()

	rc := NewRegistryClient(srv.URL)
	got, err := rc.FetchIndex()
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}

	if len(got.Plugins) != 2 {
		t.Fatalf("expected 2 plugins, got %d", len(got.Plugins))
	}
	if got.RegistryVersion != "1.0" {
		t.Errorf("registry version = %q, want %q", got.RegistryVersion, "1.0")
	}
	if got.Plugins[0].Name != "example-cloud" {
		t.Errorf("first plugin name = %q, want %q", got.Plugins[0].Name, "example-cloud")
	}
	if got.Plugins[1].Version != "1.0.0" {
		t.Errorf("second plugin version = %q, want %q", got.Plugins[1].Version, "1.0.0")
	}
	if got.Plugins[0].Platforms["linux/amd64"].SHA256 != "abc123" {
		t.Errorf("platform map was not decoded: %#v", got.Plugins[0].Platforms)
	}
}

func TestRegistryFetchIndex_UnsupportedVersion(t *testing.T) {
	skipIfNoListener(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"registry_version":"2.0","plugins":[]}`))
	}))
	defer srv.Close()

	_, err := NewRegistryClient(srv.URL).FetchIndex()
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected unsupported version error, got %v", err)
	}
}

func TestRegistryFetchIndex_ServerError(t *testing.T) {
	skipIfNoListener(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	rc := NewRegistryClient(srv.URL)
	_, err := rc.FetchIndex()
	if err == nil {
		t.Fatal("expected error for server error response")
	}
}

func TestRegistryFetchIndex_InvalidJSON(t *testing.T) {
	skipIfNoListener(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("not json"))
	}))
	defer srv.Close()

	rc := NewRegistryClient(srv.URL)
	_, err := rc.FetchIndex()
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestRegistryLookup(t *testing.T) {
	skipIfNoListener(t)
	// Obtain the index through the public FetchIndex path, then exercise Lookup
	// (the concrete index type is defined once, in registry.go).
	index := map[string]any{
		"plugins": []map[string]any{
			{"name": "plugin-a", "version": "1.0.0"},
			{"name": "plugin-b", "version": "2.0.0"},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(index); err != nil {
			t.Errorf("encoding index: %v", err)
		}
	}))
	defer srv.Close()

	idx, err := NewRegistryClient(srv.URL).FetchIndex()
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}

	entry := idx.Lookup("plugin-b")
	if entry == nil {
		t.Fatal("expected to find plugin-b")
	}
	if entry.Version != "2.0.0" {
		t.Errorf("version = %q, want %q", entry.Version, "2.0.0")
	}

	if idx.Lookup("nonexistent") != nil {
		t.Error("expected nil for nonexistent plugin")
	}
}

func TestRegistryLookupVersion(t *testing.T) {
	idx := RegistryIndex{Plugins: []RegistryEntry{
		{Name: "plugin-a", Version: "1.0.0", Platforms: map[string]PlatformDownload{"linux/amd64": {URL: "one", SHA256: "sha-one"}}},
		{Name: "plugin-a", Version: "2.0.0", Platforms: map[string]PlatformDownload{"linux/amd64": {URL: "two", SHA256: "sha-two"}}},
	}}

	entry := idx.LookupVersion("plugin-a", "2.0.0")
	if entry == nil || entry.Platforms["linux/amd64"].URL != "two" {
		t.Fatalf("LookupVersion returned %#v", entry)
	}
	if idx.LookupVersion("plugin-a", "3.0.0") != nil {
		t.Fatal("expected nil for missing version")
	}
}

func TestRegistryResolveArtifact_AllPlatforms(t *testing.T) {
	entry := RegistryEntry{Name: "example-hosted-provider", Platforms: map[string]PlatformDownload{
		"darwin/amd64": {URL: "darwin-amd64", SHA256: "sha-darwin-amd64"},
		"darwin/arm64": {URL: "darwin-arm64", SHA256: "sha-darwin-arm64"},
		"linux/amd64":  {URL: "linux-amd64", SHA256: "sha-linux-amd64"},
		"linux/arm64":  {URL: "linux-arm64", SHA256: "sha-linux-arm64"},
	}}
	for key, want := range entry.Platforms {
		t.Run(key, func(t *testing.T) {
			parts := strings.Split(key, "/")
			got, err := entry.ResolveArtifact(parts[0], parts[1])
			if err != nil {
				t.Fatalf("ResolveArtifact: %v", err)
			}
			if got != want {
				t.Errorf("artifact = %#v, want %#v", got, want)
			}
		})
	}
}

func TestRegistryResolveArtifact_NoArtifactForPlatform(t *testing.T) {
	entry := RegistryEntry{Name: "example-hosted-provider", Platforms: map[string]PlatformDownload{
		"linux/amd64": {URL: "linux-amd64", SHA256: "sha-linux-amd64"},
	}}
	t.Run("binary platforms", func(t *testing.T) {
		_, err := entry.ResolveArtifact("darwin", "arm64")
		if err == nil || !strings.Contains(err.Error(), "darwin/arm64") || !strings.Contains(err.Error(), "linux/amd64") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	t.Run("source archive", func(t *testing.T) {
		sourceURL := "https://example.com/source.tar.gz"
		entry.SourceURL = &sourceURL
		_, err := entry.ResolveArtifact("darwin", "arm64")
		if err == nil || !strings.Contains(err.Error(), "source") {
			t.Fatalf("expected source availability in error, got %v", err)
		}
	})
}

func TestRegistryResolveArtifact_EmptyURLOrSHA(t *testing.T) {
	for name, artifact := range map[string]PlatformDownload{
		"empty URL":    {SHA256: "sha"},
		"empty SHA256": {URL: "https://example.com/plugin.tar.gz"},
	} {
		t.Run(name, func(t *testing.T) {
			entry := RegistryEntry{Name: "plugin", Platforms: map[string]PlatformDownload{"linux/amd64": artifact}}
			if _, err := entry.ResolveArtifact("linux", "amd64"); err == nil {
				t.Fatal("expected incomplete artifact to return an error")
			}
		})
	}
}

func TestRegistryEntry_SourceFallbackURL(t *testing.T) {
	sourceURL := "https://example.com/plugin-source.tar.gz"
	tests := []struct {
		name       string
		entry      RegistryEntry
		wantURL    string
		wantExists bool
	}{
		{
			name: "binary present for platform",
			entry: RegistryEntry{
				Platforms: map[string]PlatformDownload{
					"linux/amd64": {URL: "https://example.com/plugin.tar.gz", SHA256: "abc123"},
				},
				SourceURL: &sourceURL,
			},
		},
		{
			name:       "no binary and source present",
			entry:      RegistryEntry{SourceURL: &sourceURL},
			wantURL:    sourceURL,
			wantExists: true,
		},
		{
			name:  "no binary and no source",
			entry: RegistryEntry{},
		},
		{
			name: "binary with empty URL and source present",
			entry: RegistryEntry{
				Platforms: map[string]PlatformDownload{
					"linux/amd64": {SHA256: "abc123"},
				},
				SourceURL: &sourceURL,
			},
			wantURL:    sourceURL,
			wantExists: true,
		},
		{
			name: "binary with empty SHA and source present",
			entry: RegistryEntry{
				Platforms: map[string]PlatformDownload{
					"linux/amd64": {URL: "https://example.com/plugin.tar.gz"},
				},
				SourceURL: &sourceURL,
			},
			wantURL:    sourceURL,
			wantExists: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotURL, gotExists := tt.entry.SourceFallbackURL("linux", "amd64")
			if gotURL != tt.wantURL || gotExists != tt.wantExists {
				t.Fatalf("SourceFallbackURL() = (%q, %t), want (%q, %t)", gotURL, gotExists, tt.wantURL, tt.wantExists)
			}
		})
	}
}

func TestDownloadSourceArchive_ExtractsAndDigests(t *testing.T) {
	skipIfNoListener(t)
	archiveData, checksum := createTestArchive(t, map[string]string{
		"source/go.mod":  "module example.com/source\n\ngo 1.24\n",
		"source/main.go": "package main\nfunc main() {}\n",
	})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.tar.gz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(archiveData)
	}))
	defer srv.Close()

	parentDir := t.TempDir()
	extractDir, digest, err := DownloadSourceArchive(srv.URL+"/source.tar.gz", parentDir, srv.Client())
	if err != nil {
		t.Fatalf("DownloadSourceArchive: %v", err)
	}
	if digest != checksum {
		t.Errorf("digest = %q, want %q", digest, checksum)
	}
	if _, err := os.Stat(filepath.Join(extractDir, "go.mod")); err != nil {
		t.Fatalf("expected extracted go.mod: %v", err)
	}
	if err := os.RemoveAll(extractDir); err != nil {
		t.Fatalf("cleaning up extraction directory: %v", err)
	}
	if _, err := os.Stat(extractDir); !os.IsNotExist(err) {
		t.Fatalf("extraction directory still exists after cleanup: %v", err)
	}

	if extractDir, _, err := DownloadSourceArchive(srv.URL+"/missing.tar.gz", parentDir, srv.Client()); err == nil {
		t.Fatal("expected error for missing source archive")
	} else if extractDir != "" {
		t.Fatalf("extractDir = %q on 404, want empty", extractDir)
	}
}

func TestDownloadSourceArchive_RejectsNonHTTPS(t *testing.T) {
	skipIfNoListener(t)
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	extractDir, _, err := DownloadSourceArchive(srv.URL+"/source.tar.gz", t.TempDir(), srv.Client())
	if err == nil {
		t.Fatal("expected non-HTTPS source URL to be rejected")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "https") {
		t.Fatalf("error = %q, want mention of https", err)
	}
	if extractDir != "" {
		t.Fatalf("extractDir = %q on HTTPS rejection, want empty", extractDir)
	}
	if requests != 0 {
		t.Fatalf("source server received %d requests, want none", requests)
	}
}

func TestRegistryInstall_Success(t *testing.T) {
	skipIfNoListener(t)
	// Build a tar.gz containing a valid plugin.
	archiveData, checksum := createTestArchive(t, map[string]string{
		"plugin.yaml": testPluginManifest,
		"bin/test":    "#!/bin/sh\necho hello",
	})

	// Serve the archive.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(archiveData)
	}))
	defer srv.Close()

	entry := &RegistryEntry{
		Name:    "test-remote",
		Version: "1.0.0",
		Platforms: map[string]PlatformDownload{
			runtime.GOOS + "/" + runtime.GOARCH: {URL: srv.URL + "/test-remote-1.0.0.tar.gz", SHA256: checksum},
		},
	}

	destDir := t.TempDir()
	if err := Install(entry, destDir, srv.Client()); err != nil {
		t.Fatalf("Install: %v", err)
	}

	// Verify the plugin was installed.
	manifestPath := filepath.Join(destDir, "test-remote", "plugin.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("reading installed manifest: %v", err)
	}

	m, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("parsing installed manifest: %v", err)
	}
	if m.Name != "test-remote" {
		t.Errorf("name = %q, want %q", m.Name, "test-remote")
	}
}

func TestRegistryInstall_JSONManifest(t *testing.T) {
	skipIfNoListener(t)
	const manifestJSON = `{"name":"json-remote","version":"1.0.0","entry_point":"bin/json-remote","platforms":{"linux/amd64":{"binary_path":"bin/json-remote"},"darwin/arm64":{"binary_path":"bin/json-remote"}},"components":{"storage":{"enabled":true}}}`
	archiveData, checksum := createTestArchive(t, map[string]string{
		"plugin.json":     manifestJSON,
		"bin/json-remote": "#!/bin/sh\necho hello",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archiveData)
	}))
	defer srv.Close()

	entry := &RegistryEntry{
		Name:    "json-remote",
		Version: "1.0.0",
		Platforms: map[string]PlatformDownload{
			runtime.GOOS + "/" + runtime.GOARCH: {
				URL:    srv.URL + "/json-remote-1.0.0.tar.gz",
				SHA256: checksum,
			},
		},
	}

	destDir := t.TempDir()
	if err := Install(entry, destDir, srv.Client()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(destDir, "json-remote", "plugin.json"))
	if err != nil {
		t.Fatalf("reading installed plugin.json: %v", err)
	}
	manifest, err := ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("ParsePackageManifest: %v", err)
	}
	if manifest.Name != "json-remote" {
		t.Errorf("name = %q, want %q", manifest.Name, "json-remote")
	}
	if manifest.EntryPoint != "bin/json-remote" {
		t.Errorf("entry_point = %q, want %q", manifest.EntryPoint, "bin/json-remote")
	}
	if len(manifest.Platforms) == 0 {
		t.Error("platforms were not preserved in installed plugin.json")
	}
}

func TestRegistryInstall_StripsWrappingDir(t *testing.T) {
	skipIfNoListener(t)
	archiveData, checksum := createTestArchive(t, map[string]string{
		"test-remote/plugin.yaml": testPluginManifest,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archiveData)
	}))
	defer srv.Close()

	entry := &RegistryEntry{
		Name:    "test-remote",
		Version: "1.0.0",
		Platforms: map[string]PlatformDownload{
			runtime.GOOS + "/" + runtime.GOARCH: {URL: srv.URL + "/test-remote-1.0.0.tar.gz", SHA256: checksum},
		},
	}

	destDir := t.TempDir()
	if err := Install(entry, destDir, srv.Client()); err != nil {
		t.Fatalf("Install: %v", err)
	}

	if _, err := os.Stat(filepath.Join(destDir, "test-remote", "plugin.yaml")); err != nil {
		t.Fatalf("expected stripped manifest to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destDir, "test-remote", "test-remote")); !os.IsNotExist(err) {
		t.Fatalf("expected wrapping directory not to be installed, stat err: %v", err)
	}
}

func TestRegistryInstall_ReturnsCloseError(t *testing.T) {
	skipIfNoListener(t)
	archiveData, checksum := createTestArchive(t, map[string]string{
		"plugin.yaml": testPluginManifest,
		"bin/test":    "#!/bin/sh\necho hello",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archiveData)
	}))
	defer srv.Close()

	orig := createPluginArchiveTempFile
	createPluginArchiveTempFile = func(dir, pattern string) (pluginArchiveFile, error) {
		f, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		return failingClosePluginArchiveFile{f}, nil
	}
	t.Cleanup(func() { createPluginArchiveTempFile = orig })

	entry := &RegistryEntry{
		Name:    "test-remote",
		Version: "1.0.0",
		Platforms: map[string]PlatformDownload{
			runtime.GOOS + "/" + runtime.GOARCH: {URL: srv.URL + "/test-remote-1.0.0.tar.gz", SHA256: checksum},
		},
	}

	err := Install(entry, t.TempDir(), srv.Client())
	if err == nil {
		t.Fatal("expected error from failing Close")
	}
	if !strings.Contains(err.Error(), "closing archive for plugin") {
		t.Errorf("error should mention closing archive for plugin, got: %v", err)
	}
}

// failingClosePluginArchiveFile wraps a real archive temp file so writes
// succeed but Close reports an error.
type failingClosePluginArchiveFile struct {
	*os.File
}

func (f failingClosePluginArchiveFile) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	return errors.New("injected close failure")
}

func TestRegistryInstall_ChecksumMismatch(t *testing.T) {
	skipIfNoListener(t)
	archiveData, _ := createTestArchive(t, map[string]string{
		"plugin.yaml": testPluginManifest,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(archiveData)
	}))
	defer srv.Close()

	entry := &RegistryEntry{
		Name:    "test-remote",
		Version: "1.0.0",
		Platforms: map[string]PlatformDownload{
			runtime.GOOS + "/" + runtime.GOARCH: {URL: srv.URL + "/test.tar.gz", SHA256: strings.Repeat("0", 64)},
		},
	}

	destDir := t.TempDir()
	err := Install(entry, destDir, srv.Client())
	if err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("error should mention checksum mismatch, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(destDir, entry.Name)); !os.IsNotExist(statErr) {
		t.Errorf("plugin directory should not exist after checksum mismatch, stat error: %v", statErr)
	}
}

func TestRegistryInstall_NilEntry(t *testing.T) {
	err := Install(nil, t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected error for nil entry")
	}
}

func TestPluginUninstall(t *testing.T) {
	pluginsDir := t.TempDir()

	// Create a fake installed plugin.
	pluginDir := filepath.Join(pluginsDir, "test-plugin")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Uninstall("test-plugin", pluginsDir); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}

	// Verify it was removed.
	if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
		t.Error("plugin directory should have been removed")
	}
}

func TestPluginUninstall_NotInstalled(t *testing.T) {
	err := Uninstall("nonexistent", t.TempDir())
	if err == nil {
		t.Fatal("expected error for uninstalling nonexistent plugin")
	}
	if !strings.Contains(err.Error(), "not installed") {
		t.Errorf("error should mention not installed, got: %v", err)
	}
}

func TestPluginUninstall_EmptyName(t *testing.T) {
	err := Uninstall("", t.TempDir())
	if err == nil {
		t.Fatal("expected error for empty name")
	}
}

func TestPluginUninstall_DotName(t *testing.T) {
	pluginsDir := t.TempDir()
	sentinel := filepath.Join(pluginsDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Uninstall(".", pluginsDir)
	if err == nil {
		t.Fatal("expected error for dot plugin name")
	}
	if !strings.Contains(err.Error(), "invalid plugin name") {
		t.Errorf("error should mention invalid plugin name, got: %v", err)
	}
	if _, err := os.Stat(pluginsDir); err != nil {
		t.Fatalf("plugins directory should still exist: %v", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil {
		t.Fatalf("sentinel should still exist: %v", err)
	} else if string(data) != "keep" {
		t.Fatalf("sentinel content = %q, want %q", data, "keep")
	}
}

func TestPluginUninstall_PathTraversal(t *testing.T) {
	err := Uninstall("../etc", t.TempDir())
	if err == nil {
		t.Fatal("expected error for path traversal")
	}
}

func TestNewRegistryClient_DefaultURL(t *testing.T) {
	rc := NewRegistryClient("")
	if rc.URL != DefaultRegistryURL {
		t.Errorf("URL = %q, want %q", rc.URL, DefaultRegistryURL)
	}
}

func TestNewRegistryClient_CustomURL(t *testing.T) {
	custom := "https://custom.registry.example.com/index.json"
	rc := NewRegistryClient(custom)
	if rc.URL != custom {
		t.Errorf("URL = %q, want %q", rc.URL, custom)
	}
}

func TestRegistryInstall_PathTraversal(t *testing.T) {
	skipIfNoListener(t)
	archiveData, checksum := createTestArchive(t, map[string]string{
		"plugin.yaml": testPluginManifest,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(archiveData)
	}))
	defer srv.Close()

	cases := []struct {
		name       string
		pluginName string
	}{
		{"dot-dot slash", "../../evil"},
		{"slash prefix", "/etc/evil"},
		{"embedded slash", "foo/bar"},
		{"dot-dot only", ".."},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := &RegistryEntry{
				Name:    tc.pluginName,
				Version: "1.0.0",
				Platforms: map[string]PlatformDownload{
					runtime.GOOS + "/" + runtime.GOARCH: {URL: srv.URL + "/plugin.tar.gz", SHA256: checksum},
				},
			}
			err := Install(entry, t.TempDir(), srv.Client())
			if err == nil {
				t.Fatal("expected error for path traversal name")
			}
			if !strings.Contains(err.Error(), "invalid plugin name") {
				t.Errorf("error should mention invalid plugin name, got: %v", err)
			}
		})
	}
}

// TestExtractTarGz_ZipSlip verifies that a tar entry whose path escapes the
// destination directory (zip-slip) is rejected during extraction.
func TestExtractTarGz_ZipSlip(t *testing.T) {
	dir := t.TempDir()
	destDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// A tar entry whose path escapes destDir.
	archivePath := writeTarGz(t, map[string]string{"../escape.txt": "pwned"})

	err := extractTarGz(archivePath, destDir)
	if err == nil {
		t.Fatal("expected error for zip-slip path escaping destination")
	}
	if !strings.Contains(err.Error(), "illegal path in archive") {
		t.Errorf("error should mention illegal path, got: %v", err)
	}
	// The escaped file must not have been written outside destDir.
	if _, statErr := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(statErr) {
		t.Error("zip-slip file was written outside the destination directory")
	}
}

func TestExtractTarGz_StripsSingleTopLevelDir(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGzEntries(t, []tarEntry{
		{Name: "myplugin/", Typeflag: tar.TypeDir},
		{Name: "myplugin/plugin.yaml", Content: "x"},
		{Name: "myplugin/bin/run", Content: "y"},
	})

	if err := extractTarGz(archivePath, destDir); err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	assertFileContent(t, filepath.Join(destDir, "plugin.yaml"), "x")
	assertFileContent(t, filepath.Join(destDir, "bin", "run"), "y")
	if _, err := os.Stat(filepath.Join(destDir, "myplugin")); !os.IsNotExist(err) {
		t.Fatalf("expected wrapping directory not to exist, stat err: %v", err)
	}
}

func TestExtractTarGz_FlatLayoutNoStrip(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGz(t, map[string]string{
		"plugin.yaml": "x",
		"bin/run":     "y",
	})

	if err := extractTarGz(archivePath, destDir); err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	assertFileContent(t, filepath.Join(destDir, "plugin.yaml"), "x")
	assertFileContent(t, filepath.Join(destDir, "bin", "run"), "y")
}

func TestExtractTarGz_MixedRootNoStrip(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGz(t, map[string]string{
		"myplugin/plugin.yaml": "x",
		"other.txt":            "y",
	})

	if err := extractTarGz(archivePath, destDir); err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	assertFileContent(t, filepath.Join(destDir, "myplugin", "plugin.yaml"), "x")
	assertFileContent(t, filepath.Join(destDir, "other.txt"), "y")
}

func TestExtractTarGz_SingleRootFileNoStrip(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGz(t, map[string]string{"plugin.yaml": "x"})

	if err := extractTarGz(archivePath, destDir); err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	assertFileContent(t, filepath.Join(destDir, "plugin.yaml"), "x")
}

func TestExtractTarGzLimited_OversizeFileRejected(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	big := strings.Repeat("x", 64)
	archivePath := writeTarGz(t, map[string]string{"big.txt": big})

	err := extractTarGzLimited(archivePath, destDir, maxExtractedSize, 16, maxArchiveEntries)
	if err == nil {
		t.Fatal("expected error for archive entry exceeding the per-file cap")
	}
	if !strings.Contains(err.Error(), "maximum file size") {
		t.Errorf("error should mention maximum file size, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(destDir, "big.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("oversize file should not have been written, stat err: %v", statErr)
	}
}

func TestExtractTarGz_StripPreservesZipSlip(t *testing.T) {
	dir := t.TempDir()
	destDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGz(t, map[string]string{"pkg/../../escape.txt": "pwn"})

	err := extractTarGz(archivePath, destDir)
	if err == nil {
		t.Fatal("expected error for zip-slip path escaping destination")
	}
	if !strings.Contains(err.Error(), "illegal path in archive") {
		t.Errorf("error should mention illegal path, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(statErr) {
		t.Error("zip-slip file was written outside the destination directory")
	}
}

func TestExtractTarGz_RejectsEscapingSymlink(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGzEntries(t, []tarEntry{
		{Name: "plugin.yaml", Content: "x"},
		{Name: "evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
	})

	err := extractTarGz(archivePath, destDir)
	if err == nil {
		t.Fatal("expected escaping symlink to be rejected")
	}
	if !strings.Contains(err.Error(), "illegal symlink target") {
		t.Fatalf("error should mention illegal symlink target, got: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(destDir, "evil")); !os.IsNotExist(err) {
		t.Fatalf("expected symlink not to exist, lstat err: %v", err)
	}
}

func TestExtractTarGz_AllowsInTreeSymlink(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGzEntries(t, []tarEntry{
		{Name: "plugin.yaml", Content: "x"},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "plugin.yaml"},
	})

	if err := extractTarGz(archivePath, destDir); err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	info, err := os.Lstat(filepath.Join(destDir, "link"))
	if err != nil {
		t.Fatalf("lstat symlink: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link mode = %v, want symlink", info.Mode())
	}
	linkTarget, err := os.Readlink(filepath.Join(destDir, "link"))
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if linkTarget != "plugin.yaml" {
		t.Fatalf("link target = %q, want %q", linkTarget, "plugin.yaml")
	}
}

func TestExtractTarGz_TooManyEntries(t *testing.T) {
	// Use the injectable-cap seam with a tiny entry cap so the rejection path is
	// exercised deterministically without fabricating tens of thousands of files.
	dir := t.TempDir()
	destDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	archivePath := writeTarGz(t, map[string]string{
		"a.txt": "a",
		"b.txt": "b",
		"c.txt": "c",
	})

	err := extractTarGzLimited(archivePath, destDir, maxExtractedSize, maxArchiveSize, 2)
	if err == nil {
		t.Fatal("expected error for too many archive entries")
	}
	if !strings.Contains(err.Error(), "maximum entry count") {
		t.Errorf("error should mention maximum entry count, got: %v", err)
	}
}

// TestExtractTarGz_TooManyEntriesProductionCap exercises the production const cap
// via the default extractTarGz entrypoint to guard the wiring.
func TestExtractTarGz_TooManyEntriesProductionCap(t *testing.T) {
	destDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// maxArchiveEntries + 1 tiny entries.
	files := make(map[string]string, maxArchiveEntries+1)
	for i := 0; i <= maxArchiveEntries; i++ {
		files["files/"+strconv.Itoa(i)+".txt"] = "x"
	}
	archivePath := writeTarGz(t, files)

	err := extractTarGz(archivePath, destDir)
	if err == nil {
		t.Fatal("expected error for too many archive entries")
	}
	if !strings.Contains(err.Error(), "maximum entry count") {
		t.Errorf("error should mention maximum entry count, got: %v", err)
	}
}

// TestExtractTarGzLimited_ExceedsSizeBudget deterministically drives the
// decompression-bomb cumulative-size cap: the archive holds ~64 bytes of file
// data but the injected budget is 16 bytes, so extraction must be rejected.
func TestExtractTarGzLimited_ExceedsSizeBudget(t *testing.T) {
	dir := t.TempDir()
	destDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// One 64-byte file, well over the 16-byte budget.
	big := make([]byte, 64)
	for i := range big {
		big[i] = 'x'
	}
	archivePath := writeTarGz(t, map[string]string{"big.txt": string(big)})

	err := extractTarGzLimited(archivePath, destDir, 16, maxArchiveSize, maxArchiveEntries)
	if err == nil {
		t.Fatal("expected error for archive exceeding the extracted-size budget")
	}
	if !strings.Contains(err.Error(), "maximum extracted size") {
		t.Errorf("error should mention maximum extracted size, got: %v", err)
	}
}

// TestExtractTarGzLimited_WithinSizeBudget guards against a false positive: an
// archive under the budget must extract successfully.
func TestExtractTarGzLimited_WithinSizeBudget(t *testing.T) {
	dir := t.TempDir()
	destDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}

	content := "hello world"
	archivePath := writeTarGz(t, map[string]string{"test.txt": content})

	if err := extractTarGzLimited(archivePath, destDir, 1024, maxArchiveSize, maxArchiveEntries); err != nil {
		t.Fatalf("expected small archive to extract successfully: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(destDir, "test.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Errorf("extracted content = %q, want %q", string(data), content)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if string(data) != want {
		t.Fatalf("%s content = %q, want %q", path, string(data), want)
	}
}

// TestReadIndexCapped_ExceedsErrors proves that an index body larger than the
// cap fails closed with an explicit error rather than being silently truncated
// to the cap's worth of bytes.
func TestReadIndexCapped_ExceedsErrors(t *testing.T) {
	data, err := readIndexCapped(strings.NewReader(strings.Repeat("a", 20)), 8)
	if err == nil {
		t.Fatal("expected error for over-cap input, got nil")
	}
	if data != nil {
		t.Fatalf("expected nil data on overflow (not truncated bytes), got %d bytes", len(data))
	}
	if !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Errorf("error = %q, want it to mention exceeds maximum size", err.Error())
	}
}

// TestReadIndexCapped_WithinCap confirms an input sized exactly at the cap is
// returned in full without error.
func TestReadIndexCapped_WithinCap(t *testing.T) {
	want := strings.Repeat("a", 8)
	data, err := readIndexCapped(strings.NewReader(want), 8)
	if err != nil {
		t.Fatalf("readIndexCapped: %v", err)
	}
	if string(data) != want {
		t.Errorf("data = %q, want %q", string(data), want)
	}
}

// TestDownloadCapped_ExceedsErrors proves that a download body larger than the
// cap fails closed with an explicit error and does not return a checksum for the
// truncated bytes.
func TestDownloadCapped_ExceedsErrors(t *testing.T) {
	var dst strings.Builder
	n, sum, err := downloadCapped(&dst, strings.NewReader(strings.Repeat("x", 100)), 10)
	if err == nil {
		t.Fatal("expected error for over-cap input, got nil")
	}
	if sum != "" {
		t.Errorf("expected empty checksum on overflow, got %q", sum)
	}
	if !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Errorf("error = %q, want it to mention exceeds maximum size", err.Error())
	}
	if n <= 10 {
		t.Errorf("expected more than cap bytes read to detect overflow, got %d", n)
	}
}

// TestDownloadCapped_WithinCap confirms an in-cap body streams through fully with
// a correct SHA-256 digest.
func TestDownloadCapped_WithinCap(t *testing.T) {
	input := "hello world"
	var dst strings.Builder
	n, sum, err := downloadCapped(&dst, strings.NewReader(input), 1024)
	if err != nil {
		t.Fatalf("downloadCapped: %v", err)
	}
	if dst.String() != input {
		t.Errorf("written content = %q, want %q", dst.String(), input)
	}
	if n != int64(len(input)) {
		t.Errorf("written bytes = %d, want %d", n, len(input))
	}
	digest := sha256.Sum256([]byte(input))
	want := hex.EncodeToString(digest[:])
	if sum != want {
		t.Errorf("checksum = %q, want %q", sum, want)
	}
}
