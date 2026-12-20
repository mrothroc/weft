package gatecache

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestPrivatePair(t *testing.T) {
	for _, override := range []bool{true, false} {
		inputs := runtimepath.Inputs{Home: t.TempDir()}
		if override {
			inputs.RuntimeDir = filepath.Join(t.TempDir(), "pool")
		} else {
			home := filepath.Join(t.TempDir(), "home")
			if err := os.Symlink(inputs.Home, home); err != nil {
				t.Fatal(err)
			}
			inputs.Home = home
		}
		layout, err := inputs.Layout()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(layout.Root, 0700); err != nil {
			t.Fatal(err)
		}
		// The provider returns physical paths even with a symlinked HOME.
		layout.Root, err = filepath.EvalSymlinks(layout.Root)
		if err != nil {
			t.Fatal(err)
		}
		source, workspace := t.TempDir(), t.TempDir()
		provide := New(inputs, source)
		get := func() (Paths, error) { return provide(t.Context(), workspace, filepath.Join(source, ".git")) }
		paths, err := get()
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{paths.Build, paths.Mod} {
			info, err := os.Lstat(path)
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || filepath.Dir(path) != layout.HostGoCache() {
				t.Fatalf("unsafe cache %s %v", path, err)
			}
		}
		if again, err := get(); err != nil || again != paths {
			t.Fatalf("reuse: %+v %v", again, err)
		}
		if err := os.Remove(paths.Build); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(layout.CodexGoBuildCache(), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(layout.CodexGoBuildCache(), paths.Build); err != nil {
			t.Fatal(err)
		}
		if _, err := get(); err == nil {
			t.Fatal("accepted engine cache alias")
		}
	}
}

func TestCacheEnvironment(t *testing.T) {
	paths := Paths{Build: "/build", Mod: "/mod"}
	env := []string{"GOCACHE=engine", "HOME=/fixture", "GOMODCACHE=caller", "GOCACHE=other"}
	if got := paths.Apply(env, "/"); !slices.Equal(got, []string{"HOME=/fixture", "GOCACHE=/build", "GOMODCACHE=/mod"}) {
		t.Fatal(got)
	}
}

func TestCacheAdmissionBudget(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	paths, err := prepare(t.Context(), root, "cache", 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{paths.Build, paths.Mod} {
		if err := os.WriteFile(filepath.Join(dir, "entry"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := prepare(t.Context(), root, "cache", 2); err != errOverBudget {
		t.Fatalf("at limit: %v", err)
	}
	if _, err := prepare(t.Context(), root, "cache", 3); err != nil {
		t.Fatal(err)
	}
}
