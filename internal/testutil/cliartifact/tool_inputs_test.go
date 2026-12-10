package cliartifact

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type toolInputFixture struct{ goPath, directory string }

func newToolInputFixture(t *testing.T) toolInputFixture {
	t.Helper()
	goPath, selectionErr := capturedRealGoPath(t.Context())
	if selectionErr != nil {
		t.Fatal(selectionErr)
	}
	goPath, err := filepath.EvalSymlinks(goPath)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	owned, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owned.Close() }()
	for _, name := range []string{"git", "cc", "c++", "clang", "clang++", "gcc", "g++", "xcrun", "xcode-select", "uname", "sw_vers", "sh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if err := owned.Symlink(path, executableName(name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", directory)
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	for _, name := range []string{"CC", "CXX", "PKG_CONFIG"} {
		t.Setenv(name, "")
	}
	t.Setenv("CGO_ENABLED", "0")
	return toolInputFixture{goPath: goPath, directory: directory}
}
func (f toolInputFixture) capture(t *testing.T) (BuildContext, error) {
	t.Helper()
	return CaptureBuildContext(t.Context(), artifacts.root, f.goPath, nil)
}
func requireUnresolvedTool(t *testing.T, c BuildContext, name string) {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	var unresolved map[string]string
	if err := json.Unmarshal(fields["unresolved_tools"], &unresolved); err != nil {
		t.Fatalf("unresolved tool entry missing: %v", err)
	}
	if unresolved["unresolved:"+name] == "" {
		t.Fatalf("unresolved:%s not recorded", name)
	}
	delete(fields, "unresolved_tools")
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var without BuildContext
	if err := json.Unmarshal(raw, &without); err != nil {
		t.Fatal(err)
	}
	if contextDigest(without) == contextDigest(c) {
		t.Fatal("unresolved entry not bound into context digest")
	}
}
func testUnresolvedToolInputs(t *testing.T) {
	for _, cgo := range []string{"0", "1"} {
		t.Run("default_pkg_cgo_"+cgo, func(t *testing.T) {
			f := newToolInputFixture(t)
			t.Setenv("CGO_ENABLED", cgo)
			c, err := f.capture(t)
			if err != nil {
				t.Fatalf("defaulted missing pkg-config refused: %v", err)
			}
			if c.BuildEnvironment["CGO_ENABLED"] != cgo {
				t.Fatal("cgo fixture not effective")
			}
			requireUnresolvedTool(t, c, "PKG_CONFIG")
			if err := validateBuildContext(c, contextDigest(c)); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("default_cc_cxx", func(t *testing.T) {
		f := newToolInputFixture(t)
		owned, err := os.OpenRoot(f.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owned.Close() }()
		for _, name := range []string{"cc", "c++", "clang", "clang++", "gcc", "g++"} {
			if err := owned.Remove(executableName(name)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		c, err := f.capture(t)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"CC", "CXX", "PKG_CONFIG"} {
			requireUnresolvedTool(t, c, name)
		}
		if err := validateBuildContext(c, contextDigest(c)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("pkg_appears_digest", func(t *testing.T) {
		f := newToolInputFixture(t)
		before, err := f.capture(t)
		if err != nil {
			t.Fatalf("missing-tool baseline refused: %v", err)
		}
		requireUnresolvedTool(t, before, "PKG_CONFIG")
		owned, err := os.OpenRoot(f.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owned.Close() }()
		if err := owned.WriteFile(executableName("pkg-config"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		after, err := f.capture(t)
		if err != nil {
			t.Fatal(err)
		}
		if contextDigest(before) == contextDigest(after) {
			t.Fatal("new pkg-config did not change context digest")
		}
		if err := validateBuildContext(before, contextDigest(before)); err == nil {
			t.Fatal("newly resolvable tool validated as unchanged")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
		if err := validateBuildContext(after, contextDigest(after)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("explicit_unresolved_refused", func(t *testing.T) {
		f := newToolInputFixture(t)
		for _, value := range []string{"/nonexistent", "pkg-config", "   "} {
			t.Setenv("PKG_CONFIG", value)
			if _, err := f.capture(t); err == nil {
				t.Fatalf("explicit unresolved PKG_CONFIG accepted: %q", value)
			} else if !strings.Contains(err.Error(), "unresolved compiler executable PKG_CONFIG") {
				t.Fatal(err)
			} else {
				t.Logf("WATCHED refusal: %v", err)
			}
		}
	})
	t.Run("persisted_unresolved_refused", func(t *testing.T) {
		f := newToolInputFixture(t)
		root, err := os.OpenRoot(f.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		if err := root.WriteFile("go-env", []byte("PKG_CONFIG=/nonexistent\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOENV", filepath.Join(f.directory, "go-env"))
		if _, err := f.capture(t); err == nil {
			t.Fatal("persisted unresolved PKG_CONFIG accepted")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	})
	t.Run("resolved_cc_digest", func(t *testing.T) {
		f := newToolInputFixture(t)
		root, err := os.OpenRoot(f.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		if err := root.WriteFile("test-cc", []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		// Resolve pkg-config too, so this regression control passes on the old code.
		if err := root.WriteFile(executableName("pkg-config"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CC", filepath.Join(f.directory, "test-cc"))
		before, err := f.capture(t)
		if err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile("test-cc", []byte("#!/bin/sh\n# changed compiler\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		after, err := f.capture(t)
		if err != nil {
			t.Fatal(err)
		}
		if contextDigest(before) == contextDigest(after) {
			t.Fatal("changed resolvable CC did not change digest")
		}
		if err := validateBuildContext(before, contextDigest(before)); err == nil {
			t.Fatal("changed CC validated as unchanged")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	})
}
