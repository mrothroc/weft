package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestResolvePluginInstallDir_UserGlobal(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	checkUserPluginInstall(t, inputs, t.TempDir())
}

func TestResolvePluginInstallDirSymlinkedHome(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	// Model macOS /var -> /private/var even on hosts with a physical temp root.
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	checkUserPluginInstall(t, inputs, filepath.Join(alias, "home"))
}

func checkUserPluginInstall(t *testing.T, inputs runtimepath.ProcessInputs, tmpHome string) {
	t.Helper()
	inputs.WorkingDir = t.TempDir()
	inputs.WorkingDirErr = nil
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, b2cHomeKey(), tmpHome).Inputs

	installed := installUserPluginFixture(t, tmpHome, "my-plugin")

	got, err := resolvePluginInstallDir("my-plugin", false, inputs)
	if err != nil {
		t.Fatalf("resolvePluginInstallDir: %v", err)
	}
	if got != installed {
		t.Errorf("dir = %q, want %q", got, installed)
	}
}

// Keep the supplied HOME spelling in the inputs, but expect the resolver to
// report the physical path. Derive it independently of plugin.UserPluginDirectory.
func installUserPluginFixture(t *testing.T, home, name string) string {
	t.Helper()
	dir := filepath.Join(home, ".weft", "plugins", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return physical
}

func TestResolvePluginInstallDir_NotFound(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	tmpHome := t.TempDir()
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "HOME", tmpHome).Inputs
	_, err := resolvePluginInstallDir("ghost", false, inputs)
	if err == nil {
		t.Fatal("expected error for missing plugin")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found', got: %v", err)
	}
}

func TestResolvePluginInstallDir_ProjectOnlyMissing(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	tmpHome := t.TempDir()
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "HOME", tmpHome).Inputs
	// Install only in user dir.
	userInstall := filepath.Join(tmpHome, ".weft", "plugins", "user-only")
	if err := os.MkdirAll(userInstall, 0o755); err != nil {
		t.Fatal(err)
	}
	// Project-only flag should not fall back to user dir.
	tmpProject := t.TempDir()
	markProjectFixture(t, tmpProject)
	t.Chdir(tmpProject)
	bindProcessProject(t)

	_, err := resolvePluginInstallDir("user-only", true, inputs)
	if err == nil {
		t.Fatal("expected error when --project but plugin only exists in user dir")
	}
	if !strings.Contains(err.Error(), "project location") {
		t.Errorf("error should mention project location, got: %v", err)
	}
}
