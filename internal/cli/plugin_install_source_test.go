package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

const sourceFallbackPluginName = "source-fallback"

func buildSourceFallbackTestArchive(t *testing.T) ([]byte, string) {
	t.Helper()
	return buildTestArchive(t, map[string]string{
		"go.mod": "module example.com/source-fallback\n\ngo 1.24\n",
		"plugin.yaml": `name: source-fallback
version: 1.0.0
transport: stdio
binary: ./bin/source-fallback
components:
  gates:
    enabled: true
`,
		"cmd/source-fallback/main.go": "package main\n\nfunc main() {}\n",
	})
}

func TestInstallFromRegistrySource_BuildsAndInstalls(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	skipIfNoListener(t)

	archiveData, digest := buildSourceFallbackTestArchive(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archiveData)
	}))
	defer srv.Close()

	sourceURL := srv.URL + "/source-fallback.tar.gz"
	entry := &coreplugin.RegistryEntry{
		Name:      sourceFallbackPluginName,
		Version:   "1.0.0",
		SourceURL: &sourceURL,
	}
	pluginsDir := t.TempDir()

	var output bytes.Buffer
	previousOutput := installOutput
	installOutput = &output
	t.Cleanup(func() { installOutput = previousOutput })

	if err := installFromRegistrySource(entry, sourceURL, pluginsDir, "", false, srv.Client()); err != nil {
		t.Fatalf("installFromRegistrySource: %v", err)
	}

	installedBinary := filepath.Join(pluginsDir, sourceFallbackPluginName, "bin", sourceFallbackPluginName)
	info, err := os.Stat(installedBinary)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("installed binary path %s is a directory", installedBinary)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed binary is not executable: mode=%v", info.Mode())
	}

	for _, want := range []string{"WARNING", sourceURL, digest, "NOT integrity-verified", "arbitrary code", "--source-sha256"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("install output missing %q:\n%s", want, output.String())
		}
	}
}

func TestInstallFromRegistrySource_ChecksumMismatchAborts(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	skipIfNoListener(t)

	archiveData, digest := buildSourceFallbackTestArchive(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archiveData)
	}))
	defer srv.Close()

	sourceURL := srv.URL + "/source-fallback.tar.gz"
	entry := &coreplugin.RegistryEntry{
		Name:      sourceFallbackPluginName,
		Version:   "1.0.0",
		SourceURL: &sourceURL,
	}
	pluginsDir := t.TempDir()
	installDir := filepath.Join(pluginsDir, sourceFallbackPluginName)

	var output bytes.Buffer
	previousOutput := installOutput
	installOutput = &output
	t.Cleanup(func() { installOutput = previousOutput })

	wrongDigest := strings.Repeat("0", 64)
	err := installFromRegistrySource(entry, sourceURL, pluginsDir, wrongDigest, false, srv.Client())
	if err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("error = %q, want checksum mismatch", err)
	}
	if _, statErr := os.Stat(installDir); !os.IsNotExist(statErr) {
		t.Fatalf("plugin install exists after checksum mismatch: %v", statErr)
	}
	if strings.Contains(output.String(), "Building plugin") {
		t.Fatalf("build started despite checksum mismatch:\n%s", output.String())
	}

	output.Reset()
	if err := installFromRegistrySource(entry, sourceURL, pluginsDir, strings.ToUpper(digest), false, srv.Client()); err != nil {
		t.Fatalf("installFromRegistrySource with correct checksum: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "bin", sourceFallbackPluginName)); err != nil {
		t.Fatalf("correct checksum did not install plugin: %v", err)
	}
	if !strings.Contains(output.String(), "Verified source archive SHA-256") {
		t.Fatalf("install output missing checksum confirmation:\n%s", output.String())
	}
}
