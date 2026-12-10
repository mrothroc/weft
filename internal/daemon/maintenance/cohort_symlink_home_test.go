//go:build unix

package maintenance

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0SymlinkRuntimeRegistryAndStartup(t *testing.T) {
	for _, kind := range []string{"absolute", "relative", "real"} {
		t.Run(kind, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			physical := filepath.Join(base, "home")
			if err := os.Mkdir(physical, 0700); err != nil {
				t.Fatal(err)
			}
			home := physical
			if kind != "real" {
				home = filepath.Join(base, "alias")
				target := physical
				if kind == "relative" {
					target = "home"
				}
				if err := os.Symlink(target, home); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(physical, "runtime"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv(runtimepath.Env, filepath.Join(home, "runtime"))
			// The runtime owner resolves ancestor aliases before journal creation.
			_, finish, err := StartHost(t.Context(), t.TempDir(), "request")
			if err != nil {
				t.Fatalf("startup through %s runtime: %v", kind, err)
			}
			defer func() {
				if err := finish(); err != nil {
					t.Error(err)
				}
			}()
			layout, err := runtimepath.Current()
			if err != nil {
				t.Fatal(err)
			}
			expected := filepath.Join(layout.Root, "maintenance")
			directory, err := hostDirectory()
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				registry, err := NewRegistry(directory)
				if err != nil {
					t.Fatalf("registry through %s runtime: %v", kind, err)
				}
				got, err := filepath.EvalSymlinks(registry.directory)
				if err != nil || got != expected {
					t.Fatalf("wrong physical directory: %q %v", got, err)
				}
			}
			info, err := os.Stat(expected)
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
				t.Fatalf("private directory: %v %v", info, err)
			}
			if _, err := os.Stat(filepath.Join(expected, "index.json")); err != nil {
				t.Fatal("startup did not persist its scope", err)
			}
		})
	}
}

func TestM0RegistryRefusesFinalSymlink(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "control")
	if err := os.Symlink(t.TempDir(), path); err != nil {
		t.Fatal(err)
	}
	_, err := NewRegistry(path)
	requireCohortRefusal(t, err)
}
