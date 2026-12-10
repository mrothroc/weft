package processtest

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginProjectScopeCLI(t *testing.T) {
	const name = "project-scope-probe"
	const manifest = `{"name":"project-scope-probe","version":"1.0.0","transport":"http","entry_point":"https://example.invalid","components":{"gates":{"enabled":true}},"hooks":{"pre_uninstall":{"message":"Read the cwd decoy"}}}`
	fixture := t.TempDir()
	writeProjectScopeFile(t, filepath.Join(fixture, "plugin.json"), manifest)
	// Re-enter the shared test-built CLI (no separate host build): the child
	// runs the real Execute with an isolated HOME, runtime and bundle cache.
	run := func(t *testing.T, cwd, home string, args ...string) (int, string) {
		t.Helper()
		return runStoreCommand(t, cwd, home, append([]string{"plugin"}, args...)...)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "install", args: []string{"install", "--project", fixture}},
		{name: "reload", args: []string{"reload", "--project", name}},
	} {
		t.Run("markerless-"+tc.name, func(t *testing.T) {
			cwd, home := assertMarkerFreeAncestry(t, t.TempDir()), t.TempDir()
			code, out := run(t, cwd, home, tc.args...)
			if code <= 0 || !strings.Contains(out, "weft init") || !strings.Contains(out, "project") {
				t.Errorf("expected project refusal with weft init guidance, exit=%d output=%q", code, out)
			}
			assertNoWeftEntries(t, cwd)
		})
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "remove", args: []string{"remove", "--no-sync-assets", name}},
		{name: "update", args: []string{"update", "--registry", "://", name}},
	} {
		t.Run("decoy-"+tc.name, func(t *testing.T) {
			cwd, home := assertMarkerFreeAncestry(t, t.TempDir()), t.TempDir()
			decoy := filepath.Join(cwd, ".weft", "plugins", name, "plugin.json")
			writeProjectScopeFile(t, decoy, manifest)
			code, out := run(t, cwd, home, tc.args...)
			if code <= 0 || !strings.Contains(out, "is not installed") ||
				strings.Contains(out, "Read the cwd decoy") || strings.Contains(out, "Checking for updates") {
				t.Errorf("expected user-scope miss without consuming decoy, exit=%d output=%q", code, out)
			}
			assertProjectScopeManifest(t, decoy, manifest)
		})
	}

	for _, scope := range []string{"root", "nested", "legacy-empty", "user"} {
		t.Run(scope, func(t *testing.T) {
			root := assertMarkerFreeAncestry(t, t.TempDir())
			var home string
			if scope == "user" {
				home = symlinkedPluginHome(t)
			} else {
				home = t.TempDir()
			}
			cwd, installedAt, source := root, root, "project"
			args := []string{"install", "--project", fixture}
			switch scope {
			case "user":
				installedAt, source = home, "user"
				args = []string{"install", fixture}
			case "legacy-empty":
				if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
					t.Fatal(err)
				}
			default:
				writeProjectScopeFile(t, filepath.Join(root, ".weft", "project-root"), "")
			}
			if scope == "nested" {
				cwd = filepath.Join(root, "a", "b")
				if err := os.MkdirAll(cwd, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if code, out := run(t, cwd, home, args...); code != 0 {
				t.Fatalf("install exit=%d output=%q", code, out)
			}
			dir := filepath.Join(installedAt, ".weft", "plugins", name)
			assertProjectScopeManifest(t, filepath.Join(dir, "plugin.json"), manifest)
			if scope == "user" || scope == "nested" {
				assertNoWeftEntries(t, cwd)
			}
			code, out := run(t, cwd, home, "list", "--output", "json")
			var rows []struct{ Name, Source, Directory string }
			if err := json.Unmarshal([]byte(out), &rows); code != 0 || err != nil {
				t.Fatalf("list exit=%d decode=%v output=%q", code, err, out)
			}
			physicalDir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Name == name && row.Source == source && row.Directory == physicalDir {
					return
				}
			}
			t.Errorf("list did not show %q as %s at %s: %s", name, source, physicalDir, out)
		})
	}
}

func TestPluginListReportsCanonicalUserDirectoryThroughSymlink(t *testing.T) {
	const name = "symlinked-home-probe"
	const manifest = `{"name":"symlinked-home-probe","version":"1.0.0","transport":"http","entry_point":"https://example.invalid","components":{"gates":{"enabled":true}}}`
	fixture := t.TempDir()
	writeProjectScopeFile(t, filepath.Join(fixture, "plugin.json"), manifest)
	cwd := assertMarkerFreeAncestry(t, t.TempDir())
	home := symlinkedPluginHome(t)
	if code, out := runStoreCommand(t, cwd, home, "plugin", "install", fixture); code != 0 {
		t.Fatalf("install exit=%d output=%q", code, out)
	}
	// Resolve the expected value only. The CLI receives the symlinked HOME.
	dir := filepath.Join(home, ".weft", "plugins", name)
	wantDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	code, out := runStoreCommand(t, cwd, home, "plugin", "list", "--output", "json")
	var rows []struct{ Name, Source, Directory string }
	if err := json.Unmarshal([]byte(out), &rows); code != 0 || err != nil {
		t.Fatalf("list exit=%d decode=%v output=%q", code, err, out)
	}
	for _, row := range rows {
		if row.Name == name {
			if row.Source != "user" || row.Directory != wantDir {
				t.Fatalf("list reports %q as %s at %q, want user at %q", name, row.Source, row.Directory, wantDir)
			}
			return
		}
	}
	t.Fatalf("list omitted installed plugin %q: %s", name, out)
}

func symlinkedPluginHome(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(link, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	return home
}

func writeProjectScopeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertProjectScopeManifest(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Errorf("manifest at %s changed or missing: %v", path, err)
	}
}

func assertNoWeftEntries(t *testing.T, root string) {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == ".weft" {
			entries = append(entries, path)
		}
		return err
	})
	if err != nil || len(entries) != 0 {
		t.Errorf("find %s -name .weft: entries=%v error=%v", root, entries, err)
	}
}

func TestPluginRemoveAndReloadPrintListedUserDirectoryThroughSymlink(t *testing.T) {
	const name = "symlinked-home-parity-probe"
	const manifest = `{"name":"symlinked-home-parity-probe","version":"1.0.0","transport":"http","entry_point":"https://example.invalid","components":{"gates":{"enabled":true}}}`
	fixture := t.TempDir()
	writeProjectScopeFile(t, filepath.Join(fixture, "plugin.json"), manifest)
	cwd := assertMarkerFreeAncestry(t, t.TempDir())
	home := symlinkedPluginHome(t)
	if code, out := runStoreCommand(t, cwd, home, "plugin", "install", fixture); code != 0 {
		t.Fatalf("install exit=%d output=%q", code, out)
	}
	wantDir, err := filepath.EvalSymlinks(filepath.Join(home, ".weft", "plugins", name))
	if err != nil {
		t.Fatal(err)
	}
	code, out := runStoreCommand(t, cwd, home, "plugin", "list", "--output", "json")
	var rows []struct{ Name, Source, Directory string }
	if err := json.Unmarshal([]byte(out), &rows); code != 0 || err != nil {
		t.Fatalf("list exit=%d decode=%v output=%q", code, err, out)
	}
	listed := ""
	for _, row := range rows {
		if row.Name == name && row.Source == "user" {
			listed = row.Directory
		}
	}
	if listed != wantDir {
		t.Fatalf("list reports user directory %q, want %q: %s", listed, wantDir, out)
	}
	// Reload and remove must print the same resolved spelling as list.
	code, out = runStoreCommand(t, cwd, home, "plugin", "reload", name)
	if wantLine := fmt.Sprintf("Plugin %q installed at %s\n", name, listed); code != 0 || !strings.Contains(out, wantLine) {
		t.Errorf("reload exit=%d output=%q, want line %q", code, out, wantLine)
	}
	code, out = runStoreCommand(t, cwd, home, "plugin", "remove", name)
	if wantLine := fmt.Sprintf("Removed plugin %q from %s\n", name, listed); code != 0 || !strings.Contains(out, wantLine) {
		t.Errorf("remove exit=%d output=%q, want line %q", code, out, wantLine)
	}
}
