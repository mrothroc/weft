package gotestenv

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoTelemetryOffPreservesFixtureHomeAndCaches(t *testing.T) {
	home := t.TempDir()
	cache := filepath.Join(home, "private-cache")
	env := NoTelemetry(t, append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "GOCACHE="+cache), home)
	cmd := exec.Command("go", "env", "-json", "GOTELEMETRY", "GOTELEMETRYDIR", "GOCACHE")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if err := json.Unmarshal(out, &values); err != nil {
		t.Fatal(err)
	}
	if values["GOTELEMETRY"] != "off" {
		t.Fatalf("telemetry mode=%q, want documented off", values["GOTELEMETRY"])
	}
	if values["GOCACHE"] != cache {
		t.Fatal("telemetry isolation changed the Go cache")
	}
	// A host-wide off mode must not satisfy this test: the counters directory
	// has to live under the fixture HOME the helper owns.
	rel, err := filepath.Rel(home, values["GOTELEMETRYDIR"])
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("telemetry dir %q is not inside fixture home %q (rel=%q err=%v)", values["GOTELEMETRYDIR"], home, rel, err)
	}
	if _, err := os.Stat(filepath.Join(values["GOTELEMETRYDIR"], "local")); !os.IsNotExist(err) {
		t.Fatalf("off mode opened telemetry counters: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(values["GOTELEMETRYDIR"], "mode")); err != nil || len(data) < 3 || string(data[:3]) != "off" {
		t.Fatalf("fixture mode was not disabled: %q %v", data, err)
	}
}

// An ambient query (ownedHome == "") must not touch the operator's telemetry
// mode or redirect config paths. It only sets GO_TELEMETRY_CHILD so Go stops
// forking, leaving every supplied path exactly as given.
func TestNoTelemetryAmbientBranchPreservesOperatorConfig(t *testing.T) {
	home := t.TempDir()
	cache := filepath.Join(home, "private-cache")
	config := t.TempDir()
	appdata := t.TempDir()
	// A fully controlled env: inheriting os.Environ() would leak a host
	// XDG_CONFIG_HOME or APPDATA that the ambient branch legitimately passes
	// through, and this test asserts on those exact values.
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GOCACHE=" + cache,
		"XDG_CONFIG_HOME=" + config,
		"APPDATA=" + appdata,
		"GO_TELEMETRY_CHILD=0",
	}
	got := NoTelemetry(t, env, "")
	values := map[string]string{}
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	if values["GO_TELEMETRY_CHILD"] != "2" {
		t.Fatalf("ambient child mode=%q, want 2", values["GO_TELEMETRY_CHILD"])
	}
	for key, want := range map[string]string{"HOME": home, "GOCACHE": cache, "XDG_CONFIG_HOME": config, "APPDATA": appdata} {
		if values[key] != want {
			t.Fatalf("ambient branch changed %s: got %q want %q", key, values[key], want)
		}
	}
	// The ambient branch must not run `go telemetry off`, which would write a
	// telemetry mode file under the supplied config paths.
	for _, dir := range []string{home, config, appdata} {
		if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path != dir {
				t.Fatalf("ambient branch wrote %s", path)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
