package docregions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocregionsStableEnvironmentRuntimePaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_LEAK_PROBE", "secret-not-a-path")
	for _, key := range []string{"WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE"} {
		found := false
		for _, entry := range stableEnvironment(t.TempDir()) {
			if entry == key+"="+os.Getenv(key) {
				found = true
			}
			if strings.HasPrefix(entry, "WEFT_LEAK_PROBE=") {
				t.Fatal("secret inherited")
			}
		}
		if !found {
			t.Errorf("path setting %s dropped", key)
		}
	}
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
	for _, entry := range stableEnvironment(t.TempDir()) {
		if strings.HasPrefix(entry, "WEFT_RUNTIME_DIR=") || strings.HasPrefix(entry, "WEFT_BUNDLED_PLUGIN_CACHE=") {
			t.Fatalf("empty setting retained: %s", entry)
		}
	}
}

func TestDocregionsStableEnvironmentKeepsSchedulingOnly(t *testing.T) {
	t.Setenv("GOMAXPROCS", "2")
	t.Setenv("GOFLAGS", "-tags=unwanted")
	env := strings.Join(stableEnvironment(t.TempDir()), "\n")
	if !strings.Contains(env, "GOMAXPROCS=2") || strings.Contains(env, "GOFLAGS=") {
		t.Fatalf("scheduling budget lost or semantic flags leaked: %s", env)
	}
}

func TestDocregionsStableEnvironmentConfinesGoWorkspace(t *testing.T) {
	rooted := t.TempDir()
	if err := os.WriteFile(filepath.Join(rooted, "go.work"), []byte("go 1.27.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(rooted, "go.work")
	if got := environmentValue(stableEnvironment(rooted), "GOWORK"); got != want {
		t.Fatalf("GOWORK for a repository with its own go.work = %q, want %q", got, want)
	}

	// A nested repository without its own go.work must not inherit the
	// enclosing workspace discovered by walking upward.
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, "go.work"), []byte("go 1.27.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := environmentValue(stableEnvironment(inner), "GOWORK"); got != "off" {
		t.Fatalf("GOWORK for a repository nested in a foreign workspace = %q, want %q", got, "off")
	}
}

func environmentValue(env []string, name string) string {
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func TestDocregionsStableEnvironmentRuntimePathsAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{"WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE"} {
		t.Setenv(key, "restore-on-cleanup")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		if _, present := os.LookupEnv(key); present {
			t.Fatalf("%s still present", key)
		}
	}
	for _, entry := range stableEnvironment(t.TempDir()) {
		if strings.HasPrefix(entry, "WEFT_RUNTIME_DIR=") || strings.HasPrefix(entry, "WEFT_BUNDLED_PLUGIN_CACHE=") {
			t.Fatalf("absent setting retained: %s", entry)
		}
	}
}

// Generators that build Go code need the caller's temporary directory:
// without it the go tool falls back to /tmp, which escapes the caller's
// isolation and fails where /tmp is not writable.
func TestDocregionsStableEnvironmentKeepsTemporaryDirectory(t *testing.T) {
	for _, key := range []string{"TMPDIR", "GOTMPDIR"} {
		t.Setenv(key, t.TempDir())
		if got := environmentValue(stableEnvironment(t.TempDir()), key); got != os.Getenv(key) {
			t.Errorf("%s = %q, want the caller's %q", key, got, os.Getenv(key))
		}
		t.Setenv(key, "")
		for _, entry := range stableEnvironment(t.TempDir()) {
			if strings.HasPrefix(entry, key+"=") {
				t.Errorf("empty %s retained: %s", key, entry)
			}
		}
	}
}
