package cliartifact

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testOwnedPaths(t *testing.T) {
	t.Helper()
	selected, selectionErr := capturedRealGoPath(t.Context())
	if selectionErr != nil {
		t.Fatal(selectionErr)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	compiler, err := captureGoExecutable(t.Context(), cwd, selected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixedGo(compiler.path, compiler.goroot, compiler.digest); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"version"}, {"env", "-json", "-w=GOROOT=outside"}} {
		if _, err := goOutput(t.Context(), compiler, cwd, os.Environ(), args...); err == nil {
			t.Fatal("bootstrap executed non-environment command or option")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	}
	other := filepath.Join(t.TempDir(), executableName("go"))
	if err := os.WriteFile(other, []byte("different executable"), 0600); err != nil {
		t.Fatal(err)
	}
	otherDigest, err := fileDigest(other)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []struct{ path, root, digest string }{
		{other, compiler.goroot, otherDigest},
		{compiler.path, t.TempDir(), compiler.digest},
		{compiler.path, compiler.goroot, strings.Repeat("0", 64)},
	} {
		if _, err := fixedGo(invalid.path, invalid.root, invalid.digest); err == nil {
			t.Fatal("different compiler/root/digest accepted")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	}
	changed := goExecutable{path: other, digest: compiler.digest}
	if err := changed.validate(); err == nil {
		t.Fatal("changed compiler accepted")
	} else {
		t.Logf("WATCHED refusal: %v", err)
	}
	root, err := os.MkdirTemp(t.TempDir(), "cli-artifacts-*")
	if err != nil {
		t.Fatal(err)
	}
	build, err := os.MkdirTemp(root, "build-*")
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(build, "fixture")
	name := "driver-recipe-" + strings.Repeat("a", 64) + ".json"
	path := filepath.Join(root, name)
	if err := writeCompileReceipt(path, output, []byte("receipt")); err != nil {
		t.Fatal(err)
	}
	raw, err := readSelectedInput(path)
	if err != nil || string(raw) != "receipt" {
		t.Fatalf("receipt read: %q %v", raw, err)
	}
	for _, invalid := range []string{filepath.Join(t.TempDir(), name), filepath.Join(root, "other.json")} {
		if err := writeCompileReceipt(invalid, output, nil); err == nil {
			t.Fatalf("unowned receipt accepted: %s", invalid)
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(root, 0755); err != nil {
			t.Fatal(err)
		}
		if err := writeCompileReceipt(path, output, nil); err == nil {
			t.Fatal("non-private receipt root accepted")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	}
}
