package runtimeenv

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestRunIsolatesAndRestores(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv(runtimepath.Env, "")
	var root string
	code := Run(func() int {
		layout, err := runtimepath.Current()
		if err != nil {
			t.Fatal(err)
		}
		root = layout.Root
		info, err := os.Stat(root)
		if err != nil {
			t.Fatal(err)
		}
		if !layout.Overridden || info.Mode().Perm() != 0700 {
			t.Fatalf("pool not private: %+v %v", layout, info.Mode())
		}
		return 7
	})
	if code != 7 || os.Getenv(runtimepath.Env) != "" {
		t.Fatalf("exit/env not preserved: %d", code)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("pool not removed: %v", err)
	}
}

func TestRunRejectsRestoredDefaultResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(runtimepath.Env, "")
	code := Run(func() int {
		if err := os.Setenv("HOME", home); err != nil {
			t.Fatal(err)
		}
		if err := os.Unsetenv(runtimepath.Env); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 1 {
		t.Fatalf("resolution sentinel accepted the invoking HOME's default runtime: exit=%d", code)
	}
}

func TestRunPreservesExplicitPool(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.Env, root)
	if code := Run(func() int {
		if os.Getenv(runtimepath.Env) != root {
			t.Fatal("explicit pool replaced")
		}
		return 0
	}); code != 0 {
		t.Fatalf("exit=%d", code)
	}
}

func TestRunOwnsHomeAndCache(t *testing.T) {
	t.Setenv(MarkerEnv, "")
	t.Setenv(runtimepath.AuthorityEnv, filepath.Join(t.TempDir(), "operator-authority-sentinel"))
	originalHome := t.TempDir()
	originalCache := t.TempDir()
	t.Setenv("HOME", originalHome)
	t.Setenv("USERPROFILE", originalHome)
	t.Setenv("WEFT_HOME", filepath.Join(originalHome, ".weft"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", originalCache)
	t.Setenv(runtimepath.Env, "")
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("GOMODCACHE", t.TempDir())
	keys := []string{"HOME", "USERPROFILE", "WEFT_HOME", "WEFT_BUNDLED_PLUGIN_CACHE", "GOCACHE", "GOMODCACHE", runtimepath.Env, runtimepath.AuthorityEnv}
	before := map[string]string{}
	for _, key := range keys {
		before[key] = os.Getenv(key)
	}
	var home, cache string
	code := Run(func() int {
		home, cache = os.Getenv("HOME"), os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE")
		if os.Getenv(runtimepath.AuthorityEnv) != "" {
			t.Error("Run retained the caller's authority root override")
		}

		if home == originalHome || cache == originalCache {
			t.Errorf("Run did not own HOME/cache: home=%q cache=%q", home, cache)
		}
		if os.Getenv("USERPROFILE") != home || os.Getenv("WEFT_HOME") != filepath.Join(home, ".weft") {
			t.Error("inconsistent HOME aliases")
		}
		for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
			if os.Getenv(key) != before[key] {
				t.Errorf("%s relocated", key)
			}
		}
		for _, dir := range []string{home, cache} {
			info, err := os.Stat(dir)
			if err != nil || info.Mode().Perm() != 0700 {
				t.Errorf("private directory %q: %v", dir, err)
			}
		}
		if err := os.Unsetenv(runtimepath.Env); err != nil {
			t.Fatal(err)
		}
		return 9
	})
	if code != 9 {
		t.Fatalf("private HOME default rejected: %d", code)
	}
	for _, key := range keys {
		if os.Getenv(key) != before[key] {
			t.Errorf("%s not restored", key)
		}
	}
	for _, dir := range []string{home, cache} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("owned directory survived: %q: %v", dir, err)
		}
	}
	for _, dir := range []string{originalHome, originalCache} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("caller directory removed: %v", err)
		}
	}
}

func TestRunCapturesImplicitGoCaches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOCACHE", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv(runtimepath.Env, "")
	cmd := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE")
	cmd.Env = append(os.Environ(), "GO_TELEMETRY_CHILD=2")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(out, &expected); err != nil {
		t.Fatal(err)
	}
	code := Run(func() int {
		for key, want := range expected {
			if os.Getenv(key) != want {
				t.Errorf("%s=%q want pre-HOME %q", key, os.Getenv(key), want)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if os.Getenv("GOCACHE") != "" || os.Getenv("GOMODCACHE") != "" {
		t.Fatal("implicit caches not restored")
	}
}

func TestRunExplicitCachesWithoutGoOnPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv(runtimepath.Env, "")
	if code := Run(func() int { return 0 }); code != 0 {
		t.Fatalf("exit=%d", code)
	}
}

func TestRunNestedRetainsParentPool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", "")
	code := Run(func() int {
		parentHome, parentPool := os.Getenv("HOME"), os.Getenv("WEFT_RUNTIME_DIR")
		return Run(func() int {
			if os.Getenv("HOME") != parentHome || os.Getenv("WEFT_RUNTIME_DIR") != parentPool {
				t.Error("nested setup changed inherited HOME or runtime pool")
			}
			return 0
		})
	})
	if code != 0 {
		t.Fatalf("nested Run rejected inherited private runtime: exit=%d", code)
	}
}

func TestRunInheritedMarkerPreservesFixtureEnvironment(t *testing.T) {
	for _, home := range []string{t.TempDir(), "relative-fixture-home", ""} {
		t.Run(home, func(t *testing.T) {
			t.Setenv("GO_WEFT_TEST_ISOLATED", "1")
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("WEFT_HOME", "fixture-weft-home")
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "fixture-cache")
			t.Setenv("WEFT_RUNTIME_DIR", "fixture-runtime")
			t.Setenv("GOCACHE", "")
			t.Setenv("GOMODCACHE", "")
			t.Setenv("PATH", t.TempDir())
			before := os.Environ()
			called := false
			code := Run(func() int { called = true; return 7 })
			if !called || code != 7 {
				t.Fatalf("inherited marker must run without validating HOME or querying Go: called=%v rc=%d", called, code)
			}
			if !reflect.DeepEqual(before, os.Environ()) {
				t.Fatal("inherited Run changed fixture environment")
			}
			// Missing locations must remain missing so the bundled-cache guard can
			// refuse them; inherited Run must not silently repair the fixture.
			t.Setenv("WEFT_RUNTIME_DIR", "")
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
			if code := Run(func() int {
				if os.Getenv("WEFT_RUNTIME_DIR") != "" || os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") != "" {
					t.Error("inherited Run repaired missing isolation")
				}
				return 3
			}); code != 3 {
				t.Fatalf("marker-only child status=%d", code)
			}
		})
	}
}

func TestRunMarkerOnlyOwnsOuterTree(t *testing.T) {
	t.Setenv("GO_WEFT_TEST_ISOLATED", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", "")
	outerHome := ""
	code := Run(func() int {
		outerHome = os.Getenv("HOME")
		if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" {
			t.Error("outer Run did not export isolation marker")
		}
		return Run(func() int {
			if os.Getenv("HOME") != outerHome {
				t.Error("child relocated owned HOME")
			}
			return 0
		})
	})
	if code != 0 || os.Getenv("GO_WEFT_TEST_ISOLATED") != "" {
		t.Fatalf("outer marker/status not restored: %d", code)
	}
	if _, err := os.Stat(outerHome); !os.IsNotExist(err) {
		t.Errorf("outer HOME not cleaned: %v", err)
	}
}
