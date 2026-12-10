package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/internal/testutil/bundledprereq"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Tests for bundled plugin materialization and override precedence.
// These tests verify three startup modes:
//  1. No installed plugins -> bundled plugin is materialized and active
//  2. User-installed plugin -> overrides bundled (SourceUser wins over SourceBundled)
//  3. Project-local plugin -> overrides both (SourceProject wins over all)
//
// Additionally verifies:
//   - Materialization goes through the bundled materializer+cache path
//   - Cache hit is observed on second boot (no re-materialization)
//   - Active plugin source is asserted (not just command existence)
//
// A missing materialization fails: these tests need `make build`.

// materializedMarkerName is the marker the bundled materializer writes in
// each versioned cache directory.
const materializedMarkerName = ".weft-materialized.json"

func TestBundledPlugin_Materialized_OnFirstBoot(t *testing.T) {
	projectDir := t.TempDir()
	homeDir := t.TempDir()
	cacheDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "weft.db")

	s := startMCPForBundledTest(t, homeDir, projectDir, cacheDir, dbPath)
	stopBundledMCP(t, s)

	marker := bundledprereq.RequireMaterializedArtifact(t, cacheDir, materializedMarkerName)
	t.Logf("bundled weft-local materialized marker: %s", marker)
}

func TestBundledPlugin_CacheHit_OnSecondBoot(t *testing.T) {
	projectDir := t.TempDir()
	homeDir := t.TempDir()
	cacheDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "weft.db")

	first := startMCPForBundledTest(t, homeDir, projectDir, cacheDir, dbPath)
	stopBundledMCP(t, first)

	marker := bundledprereq.RequireMaterializedArtifact(t, cacheDir, materializedMarkerName)
	// Read the marker content before the second boot so we can assert the
	// cache was not re-extracted (content-identity check is filesystem-
	// resolution-agnostic and avoids flakiness on 1s-mtime filesystems).
	contentBefore, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("read materialized marker before second boot: %v", err)
	}

	cacheMetadata := map[string]os.FileInfo{}
	for _, path := range []string{marker, filepath.Dir(marker), filepath.Dir(filepath.Dir(marker)), bundledcache.OverrideRoot(cacheDir)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		cacheMetadata[path] = info
	}

	second := startMCPForBundledTest(t, homeDir, projectDir, cacheDir, dbPath)
	stopBundledMCP(t, second)

	// Verify the same marker path still exists (no version dir churn).
	markerAfter := bundledprereq.RequireMaterializedArtifact(t, cacheDir, materializedMarkerName)
	if markerAfter != marker {
		t.Fatalf("marker path changed on second boot: before=%s after=%s (new materialization occurred)", marker, markerAfter)
	}
	// A verified hit preserves the entire marker, including the legacy
	// last_used_at field, which now records materialization rather than reuse.
	contentAfter, err := os.ReadFile(markerAfter)
	if err != nil {
		t.Fatal(err)
	}
	if string(contentBefore) != string(contentAfter) {
		t.Fatalf("warm boot changed marker: before=%s after=%s", contentBefore, contentAfter)
	}
	for path, before := range cacheMetadata {
		after, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) {
			t.Errorf("warm boot changed cache metadata: %s", path)
		}
	}

}

func TestBundledPlugin_UserInstalledOverridesBundled(t *testing.T) {
	projectDir := t.TempDir()
	homeDir := t.TempDir()
	cacheDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "weft.db")

	e2eutil.WriteConfigMode(t, projectDir, "basic")
	writeDiskPlugin(t, filepath.Join(homeDir, ".weft", "plugins"), "weft-local")

	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, dbPath, projectDir, []string{
		"HOME=" + homeDir,
		"WEFT_BUNDLED_PLUGIN_CACHE=" + cacheDir,
	}, "plugin", "list", "--output", "json")
	if err != nil {
		t.Fatalf("plugin list failed: %v\nstderr: %s", err, stderr)
	}

	info, ok := pluginListEntry(t, stdout, "weft-local")
	if !ok {
		t.Fatalf("plugin list missing weft-local:\n%s", stdout)
	}
	if info.Source != "user" {
		t.Fatalf("weft-local source = %q, want user\nstdout: %s\nstderr: %s", info.Source, stdout, stderr)
	}
}

func TestBundledPlugin_ProjectLocalOverridesBundled(t *testing.T) {
	projectDir := t.TempDir()
	homeDir := t.TempDir()
	cacheDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "weft.db")

	e2eutil.WriteConfigMode(t, projectDir, "basic")
	writeDiskPlugin(t, filepath.Join(homeDir, ".weft", "plugins"), "weft-local")
	writeDiskPlugin(t, filepath.Join(projectDir, ".weft", "plugins"), "weft-local")

	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, dbPath, projectDir, []string{
		"HOME=" + homeDir,
		"WEFT_BUNDLED_PLUGIN_CACHE=" + cacheDir,
	}, "plugin", "list", "--output", "json")
	if err != nil {
		t.Fatalf("plugin list failed: %v\nstderr: %s", err, stderr)
	}

	info, ok := pluginListEntry(t, stdout, "weft-local")
	if !ok {
		t.Fatalf("plugin list missing weft-local:\n%s", stdout)
	}
	if info.Source != "project" {
		t.Fatalf("weft-local source = %q, want project\nstdout: %s\nstderr: %s", info.Source, stdout, stderr)
	}
}

func startMCPForBundledTest(t *testing.T, homeDir, projectDir, cacheDir, dbPath string) *e2eutil.MCPSession {
	t.Helper()
	e2eutil.WriteConfigMode(t, projectDir, "basic")
	return e2eutil.StartMCPWithEnv(t, dbPath, projectDir,
		"HOME="+homeDir,
		"WEFT_BUNDLED_PLUGIN_CACHE="+cacheDir,
	)
}

func stopBundledMCP(t *testing.T, s *e2eutil.MCPSession) {
	t.Helper()
	_ = s.Stdin.Close()
	done := make(chan error, 1)
	go func() { done <- s.Cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = s.Cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

func writeDiskPlugin(t *testing.T, pluginsParentDir, pluginName string) string {
	t.Helper()
	pluginDir := filepath.Join(pluginsParentDir, pluginName)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}

	manifest := `name: ` + pluginName + `
version: 99.0.0-test-override
transport: http
endpoint: http://127.0.0.1:1
components:
  storage:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin.yaml: %v", err)
	}
	return pluginDir
}

type pluginListInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Source  string `json:"source"`
}

func pluginListEntry(t *testing.T, stdout, name string) (pluginListInfo, bool) {
	t.Helper()
	var plugins []pluginListInfo
	if err := json.Unmarshal([]byte(stdout), &plugins); err != nil {
		t.Fatalf("parse plugin list JSON: %v\nraw: %s", err, stdout)
	}
	for _, p := range plugins {
		if p.Name == name {
			return p, true
		}
	}
	return pluginListInfo{}, false
}
