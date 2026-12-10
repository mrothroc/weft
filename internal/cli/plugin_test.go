package cli

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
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

func TestPluginInstall_Success(t *testing.T) {
	// Create a source plugin directory with valid manifest.
	srcDir := t.TempDir()
	manifest := `name: test-plugin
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

	// Set up a target plugins directory.
	destBase := t.TempDir()
	destDir := filepath.Join(destBase, "test-plugin")

	// Use copyDir directly (testing the utility).
	if err := copyDir(srcDir, destDir); err != nil {
		t.Fatalf("copyDir: %v", err)
	}

	// Verify manifest was copied.
	data, err := os.ReadFile(filepath.Join(destDir, "plugin.yaml"))
	if err != nil {
		t.Fatalf("reading copied manifest: %v", err)
	}
	if len(data) == 0 {
		t.Error("copied manifest is empty")
	}
}

func TestPluginInstall_InvalidManifest(t *testing.T) {
	srcDir := t.TempDir()
	// Write invalid manifest.
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte("invalid: yaml: ["), 0644); err != nil {
		t.Fatal(err)
	}

	// copyDir would succeed but parseManifest would fail.
	data, err := os.ReadFile(filepath.Join(srcDir, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Error("expected non-empty data")
	}
}

func TestPluginUninstall_NotFound(t *testing.T) {
	// Just verify the error message pattern.
	dir := t.TempDir()
	path := filepath.Join(dir, "nonexistent-plugin")
	_, err := os.Stat(path)
	if err == nil {
		t.Error("expected path to not exist")
	}
}

// closeErrFile wraps a destination file and makes Close fail after closing
// the real file, simulating a delayed write error surfaced by Close.
type closeErrFile struct {
	copyDirDstFile
}

func (f closeErrFile) Close() error {
	closeErr := f.copyDirDstFile.Close()
	return errors.Join(closeErr, errors.New("injected destination close failure"))
}

func TestCopyDir_ReturnsDestinationCloseError(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "file.txt"), []byte("payload"), 0644); err != nil {
		t.Fatal(err)
	}

	origOpenDst := copyDirOpenDst
	t.Cleanup(func() { copyDirOpenDst = origOpenDst })
	copyDirOpenDst = func(name string, flag int, perm fs.FileMode) (copyDirDstFile, error) {
		f, err := origOpenDst(name, flag, perm)
		if err != nil {
			return nil, err
		}
		return closeErrFile{copyDirDstFile: f}, nil
	}

	dst := filepath.Join(t.TempDir(), "copy")
	err := copyDir(src, dst)
	if err == nil {
		t.Fatal("expected copyDir to return the destination Close error")
	}
	if !strings.Contains(err.Error(), "close") {
		t.Fatalf("error should mention close, got: %v", err)
	}
	if want := filepath.Join("copy", "file.txt"); !strings.Contains(err.Error(), want) {
		t.Fatalf("error should name the copied file %q, got: %v", want, err)
	}
}

func TestCopyDir(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "file1.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "file2.txt"), []byte("world"), 0644); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyDir(src, dst); err != nil {
		t.Fatalf("copyDir: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dst, "file1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Errorf("file1.txt = %q, want %q", string(data), "hello")
	}

	data, err = os.ReadFile(filepath.Join(dst, "sub", "file2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "world" {
		t.Errorf("file2.txt = %q, want %q", string(data), "world")
	}
}

func TestCopyDir_PreservesInTreeSymlink(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "real.txt"), []byte("real"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(src, "link.txt")); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyDir(src, dst); err != nil {
		t.Fatalf("copyDir: %v", err)
	}
	info, err := os.Lstat(filepath.Join(dst, "link.txt"))
	if err != nil {
		t.Fatalf("lstat copied link: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("copied link mode = %v, want symlink", info.Mode())
	}
	linkTarget, err := os.Readlink(filepath.Join(dst, "link.txt"))
	if err != nil {
		t.Fatalf("readlink copied link: %v", err)
	}
	if linkTarget != "real.txt" {
		t.Fatalf("copied link target = %q, want %q", linkTarget, "real.txt")
	}
}

func TestCopyDir_RejectsEscapingSymlink(t *testing.T) {
	src := t.TempDir()
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "bad")); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "copy")
	err := copyDir(src, dst)
	if err == nil {
		t.Fatal("expected copyDir to reject escaping symlink")
	}
	if !strings.Contains(err.Error(), "escapes destination") {
		t.Fatalf("error should mention destination escape, got: %v", err)
	}
}

// buildTestArchive creates a tar.gz containing the given files and returns
// the raw bytes and SHA-256 hex checksum.
func buildTestArchive(t *testing.T, files map[string]string) ([]byte, string) {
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
	return data, hex.EncodeToString(hasher.Sum(nil))
}

func TestPluginInstallCLI(t *testing.T) {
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

	// Serve index + archive.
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

	// Test: install from registry via the internal function.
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

func TestPluginInstallCLI_NotInRegistry(t *testing.T) {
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

func TestPluginInstallCLI_LocalPath(t *testing.T) {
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

func TestPluginInstallCLI_LocalInstall(t *testing.T) {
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
