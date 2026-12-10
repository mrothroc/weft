package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectGoSourceLayout_Positive(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.com/p\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(src, "cmd", "my-plugin")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte("package main\nfunc main(){}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	got, ok := detectGoSourceLayout(src, "my-plugin")
	if !ok {
		t.Fatalf("expected detection to succeed")
	}
	if got != cmdDir {
		t.Errorf("cmdDir = %q, want %q", got, cmdDir)
	}
}

func TestDetectGoSourceLayout_NoGoMod(t *testing.T) {
	src := t.TempDir()
	cmdDir := filepath.Join(src, "cmd", "my-plugin")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte("package main\nfunc main(){}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, ok := detectGoSourceLayout(src, "my-plugin"); ok {
		t.Errorf("expected detection to fail without go.mod")
	}
}

func TestDetectGoSourceLayout_NoMainGo(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.com/p\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := detectGoSourceLayout(src, "my-plugin"); ok {
		t.Errorf("expected detection to fail without cmd/my-plugin/main.go")
	}
}

func TestDetectGoSourceLayout_EmptyPluginName(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.com/p\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := detectGoSourceLayout(src, ""); ok {
		t.Errorf("expected detection to fail for empty plugin name")
	}
}

func TestBuildGoPluginBinary_BuildsAndProducesExecutable(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.com/buildable\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(src, "cmd", "buildable")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatal(err)
	}
	main := `package main

import "fmt"

func main() { fmt.Println("hello") }
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(main), 0644); err != nil {
		t.Fatal(err)
	}

	binPath, err := buildGoPluginBinary(src, "buildable")
	if err != nil {
		t.Fatalf("buildGoPluginBinary: %v", err)
	}
	info, err := os.Stat(binPath)
	if err != nil {
		t.Fatalf("stat built binary: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("expected file, got directory")
	}
	if info.Mode().Perm()&0111 == 0 {
		t.Errorf("built binary is not executable: mode=%v", info.Mode())
	}
	wantPath := filepath.Join(src, "dist", "buildable")
	if binPath != wantPath {
		t.Errorf("binPath = %q, want %q", binPath, wantPath)
	}
}

func TestBuildGoPluginBinary_MissingMainErrorsHelpfully(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.com/p\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := buildGoPluginBinary(src, "my-plugin")
	if err == nil {
		t.Fatal("expected error when cmd/<name>/main.go is missing")
	}
	if !strings.Contains(err.Error(), "cmd") || !strings.Contains(err.Error(), "main.go") {
		t.Errorf("error should mention expected cmd/<name>/main.go path, got: %v", err)
	}
}

func TestBuildGoPluginBinary_NoGoMod(t *testing.T) {
	src := t.TempDir()
	_, err := buildGoPluginBinary(src, "my-plugin")
	if err == nil {
		t.Fatal("expected error when go.mod is missing")
	}
	if !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("error should mention go.mod, got: %v", err)
	}
}

func TestInstallBuiltBinary_CopiesAndChmodsExecutable(t *testing.T) {
	srcBin := filepath.Join(t.TempDir(), "src-bin")
	if err := os.WriteFile(srcBin, []byte("#!/bin/sh\necho hi\n"), 0644); err != nil {
		t.Fatal(err)
	}

	staging := t.TempDir()
	if err := installBuiltBinary(srcBin, staging, "my-plugin"); err != nil {
		t.Fatalf("installBuiltBinary: %v", err)
	}

	installed := filepath.Join(staging, "bin", "my-plugin")
	info, err := os.Stat(installed)
	if err != nil {
		t.Fatalf("stat installed: %v", err)
	}
	if info.Mode().Perm()&0111 == 0 {
		t.Errorf("installed binary not executable: %v", info.Mode())
	}
	data, err := os.ReadFile(installed)
	if err != nil {
		t.Fatalf("read installed: %v", err)
	}
	if !strings.Contains(string(data), "echo hi") {
		t.Errorf("installed binary content mismatch: %s", data)
	}
}

func TestInstallBuiltBinary_EmptyPluginName(t *testing.T) {
	if err := installBuiltBinary("/dev/null", t.TempDir(), ""); err == nil {
		t.Fatal("expected error for empty plugin name")
	}
}

// TestPluginInstallFromLocal_BuildsGoSource exercises the end-to-end
// build-during-install path: when the source dir contains go.mod +
// cmd/<name>/main.go AND buildIfGoSource=true, the installer should:
//
//  1. Run `go build` against the source
//  2. Place the produced binary at <installDir>/bin/<name>
//  3. Continue with the existing manifest copy + atomic rename
func TestPluginInstallFromLocal_BuildsGoSource(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}

	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module example.com/bi\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	const manifest = `name: build-it
version: 0.1.0
transport: stdio
binary: ./bin/build-it
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(srcDir, "cmd", "build-it")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatal(err)
	}
	const main = `package main

import "fmt"

func main() { fmt.Println("ok") }
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(main), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	if err := installFromLocal(srcDir, pluginsDir, false, true); err != nil {
		t.Fatalf("installFromLocal: %v", err)
	}

	installedBin := filepath.Join(pluginsDir, "build-it", "bin", "build-it")
	info, err := os.Stat(installedBin)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("expected file at %s, got directory", installedBin)
	}
	if info.Mode().Perm()&0111 == 0 {
		t.Errorf("installed binary not executable: mode=%v", info.Mode())
	}
}

// TestPluginInstallFromLocal_GoModWithoutCmdErrors verifies the misconfiguration
// guard: a source with go.mod but no cmd/<name>/main.go is an error rather than
// a silent fall-through. Without this guard a stdio plugin would install with
// no binary and fail at handshake.
func TestPluginInstallFromLocal_GoModWithoutCmdErrors(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module example.com/x\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	const manifest = `name: misconfigured
version: 0.1.0
transport: stdio
binary: ./bin/misconfigured
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	err := installFromLocal(srcDir, pluginsDir, false, true)
	if err == nil {
		t.Fatal("expected error when go.mod present but cmd/<name>/main.go missing")
	}
	if !strings.Contains(err.Error(), "cmd") || !strings.Contains(err.Error(), "main.go") {
		t.Errorf("error should mention cmd/<name>/main.go, got: %v", err)
	}
	// Install target must not exist (no partial state).
	if _, statErr := os.Stat(filepath.Join(pluginsDir, "misconfigured")); statErr == nil {
		t.Errorf("install target should not exist after build failure")
	}
}

// TestPluginInstallFromLocal_NoBuildSkipsBuild verifies the --no-build escape
// hatch: when buildIfGoSource=false the installer never runs `go build` even
// for a perfectly valid Go layout. Useful for offline / pre-built artifacts.
func TestPluginInstallFromLocal_NoBuildSkipsBuild(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("this is not valid go.mod"), 0644); err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(srcDir, "cmd", "no-build")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte("this would not compile"), 0644); err != nil {
		t.Fatal(err)
	}
	const manifest = `name: no-build
version: 0.1.0
transport: stdio
binary: ./bin/no-build
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	// With buildIfGoSource=false, the bogus go.mod is irrelevant.
	if err := installFromLocal(srcDir, pluginsDir, false, false); err != nil {
		t.Fatalf("installFromLocal with no-build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pluginsDir, "no-build", "plugin.yaml")); err != nil {
		t.Errorf("manifest should be installed even when build is skipped: %v", err)
	}
}
