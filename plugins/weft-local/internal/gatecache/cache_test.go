package gatecache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		get := func() (Paths, error) { return provide(testScope(t), workspace, filepath.Join(source, ".git")) }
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
	paths, err := prepare(testScope(t), root, "cache", 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{paths.Build, paths.Mod} {
		if err := os.WriteFile(filepath.Join(dir, "entry"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := prepare(testScope(t), root, "cache", 2); !errors.Is(err, errOverBudget) {
		t.Fatalf("at limit: %v", err)
	}
	if _, err := prepare(testScope(t), root, "cache", 3); err != nil {
		t.Fatal(err)
	}
}

func TestCacheBudgetRefusal(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	const name = "cache user's $dir"
	paths, err := prepare(testScope(t), root, name, 10)
	if err != nil {
		t.Fatal(err)
	}
	dir := strings.ReplaceAll(filepath.Dir(paths.Build), "'", "'\"'\"'")
	for _, tc := range []struct {
		build, mod int
		limit      int64
		suffix     string
	}{
		{6, 2, 5, "To clean build only, run GOENV=off GOFLAGS= GOCACHE='%s/build' go clean -cache"},
		{2, 3, 5, "To clean build only, run GOENV=off GOFLAGS= GOCACHE='%s/build' go clean -cache"},
		{1, 5, 5, "Modules alone reach the limit. Build cleanup will not suffice. Confirm you can restore dependencies before clearing both caches. Then run GOENV=off GOFLAGS= GOCACHE='%[1]s/build' go clean -cache && GOENV=off GOFLAGS= GOMODCACHE='%[1]s/mod' go clean -modcache"},
	} {
		for leaf, n := range map[string]int{paths.Build: tc.build, paths.Mod: tc.mod} {
			if err := os.WriteFile(filepath.Join(leaf, "entry"), make([]byte, n), 0600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := prepare(testScope(t), root, name, tc.limit)
		total := tc.build + tc.mod
		want := fmt.Sprintf("'%s' uses %d bytes (build %d bytes, mod %d bytes, limit %d bytes). Stop new evaluations and wait for all cache users to exit. ", dir, total, tc.build, tc.mod, tc.limit) + fmt.Sprintf(tc.suffix, dir)
		if !errors.Is(err, errOverBudget) || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
		if _, err := prepare(testScope(t), root, name, int64(total+1)); err != nil {
			t.Fatal(err)
		}
		for leaf, n := range map[string]int{paths.Build: tc.build, paths.Mod: tc.mod} {
			if info, err := os.Stat(filepath.Join(leaf, "entry")); err != nil || info.Size() != int64(n) {
				t.Fatal("admission changed cache contents")
			}
		}
	}
}

// Keep earlier admissions active through subsequent refusal checks.
func testScope(t *testing.T) context.Context {
	ctx, s := WithScope(t.Context())
	t.Cleanup(func() { s.Finish(ctx, true) })
	return ctx
}
