package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestPluginProjectScopeRefusesEmptyRoot(t *testing.T) {
	t.Setenv("WEFT_DB", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Chdir(t.TempDir())
	bindProcessProject(t)
	if root := boundProject().root; root != "" {
		t.Fatalf("fixture has a bound root %q", root)
	}

	assertRefusal := func(t *testing.T, err error) {
		t.Helper()
		var navigation *NavigationalError
		var refusal *plugin.ProtocolError
		if !errors.As(err, &navigation) || !errors.As(err, &refusal) || refusal.Code != "NO_PROJECT_STORE" {
			t.Fatalf("expected typed no-project refusal, got %T: %v", err, err)
		}
		if !strings.Contains(navigation.Suggestion, "weft init") || !strings.Contains(navigation.Suggestion, "project") {
			t.Errorf("missing project navigation guidance: %q", navigation.Suggestion)
		}
	}
	t.Run("required-root", func(t *testing.T) {
		assertRefusal(t, requireProjectRoot(""))
	})
	t.Run("project-base", func(t *testing.T) {
		base, err := boundProject().pluginInstallBase()
		if base != "" {
			t.Errorf("unbound project supplied install base %q", base)
		}
		assertRefusal(t, err)
	})
	t.Run("project-install-dir", func(t *testing.T) {
		dir, err := resolvePluginInstallDir("missing", true, runtimepath.CaptureProcess())
		if dir != "" {
			t.Errorf("unbound project supplied install directory %q", dir)
		}
		assertRefusal(t, err)
	})
}

func TestPluginLookupProjectPrecedence(t *testing.T) {
	const name = "scope-copy"
	for _, tc := range []struct {
		name  string
		bound bool
	}{
		{name: "unbound"},
		{name: "bound", bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := canonicalTempDir(t)
			homeParent := t.TempDir()
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(homeParent, link); err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(link, "home")
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			projectBase := filepath.Join(root, ".weft", "plugins")
			userBase := filepath.Join(home, ".weft", "plugins")
			writePluginLookupFixture(t, projectBase, name, "1.0.0")
			writePluginLookupFixture(t, userBase, name, "2.0.0")
			wantBase, otherBase, wantVersion := userBase, projectBase, "2.0.0"
			if tc.bound {
				markProjectFixture(t, root)
				wantBase, otherBase, wantVersion = projectBase, userBase, "1.0.0"
			}
			t.Chdir(root)
			bindProcessProject(t)
			if got := boundProject().root; (got != "") != tc.bound {
				t.Fatalf("fixture resolved to %q, want bound=%t", got, tc.bound)
			}
			t.Run("reload", func(t *testing.T) {
				// The user scope is canonical at its owner, plugin.UserPluginDirectory.
				physicalBase, err := filepath.EvalSymlinks(wantBase)
				if err != nil {
					t.Fatal(err)
				}
				inputs := runtimepath.CaptureProcess()
				inputs.WorkingDir = home
				dir, err := resolvePluginInstallDir(name, false, inputs)
				if want := filepath.Join(physicalBase, name); err != nil || dir != want {
					t.Errorf("reload lookup = (%q, %v), want (%q, nil)", dir, err, want)
				}
			})
			t.Run("update", func(t *testing.T) {
				physicalBase, err := filepath.EvalSymlinks(wantBase)
				if err != nil {
					t.Fatal(err)
				}
				version, base, err := findInstalledPlugin(name)
				if err != nil || version != wantVersion || base != physicalBase {
					t.Errorf("update lookup = (%q, %q, %v), want (%q, %q, nil)", version, base, err, wantVersion, physicalBase)
				}
			})
			t.Run("remove", func(t *testing.T) {
				if err := removePlugin(name); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(wantBase, name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("expected removal from %s, stat error = %v", wantBase, err)
				}
				if _, err := os.Stat(filepath.Join(otherBase, name, "plugin.json")); err != nil {
					t.Errorf("lookup touched the other copy at %s: %v", otherBase, err)
				}
			})
		})
	}
}

func writePluginLookupFixture(t *testing.T, base, name, version string) {
	t.Helper()
	dir := filepath.Join(base, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":%q,"version":%q,"transport":"http","entry_point":"https://example.invalid","components":{"gates":{"enabled":true}}}`, name, version)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
}
