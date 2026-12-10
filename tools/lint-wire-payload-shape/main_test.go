package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitExtraFiles(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"a.go", []string{"a.go"}},
		{"a.go b.go", []string{"a.go", "b.go"}},
		{"a.go,b.go", []string{"a.go", "b.go"}},
		{"a.go\nb.go\n", []string{"a.go", "b.go"}},
		{" a.go ,\t b.go \n", []string{"a.go", "b.go"}},
	}
	for _, c := range cases {
		got := splitExtraFiles(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitExtraFiles(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// offenderSrc is a hand-rolled CodeReviewProjectData wire mirror — the base
// contract's fingerprint keys. The reserved selftest-scratch basename suffix
// means a tree-resident copy must be SKIPPED, while an explicitly-fed copy via
// -extra-file must FIRE.
const offenderSrc = `//go:build selftest_only_never_built
package cli

import "encoding/json"

func _scratch() ([]byte, error) {
	p := map[string]any{
		"file_path":    "foo.go",
		"file_content": "package foo",
		"context":      "test",
	}
	return json.Marshal(p)
}
`

// buildTool compiles the lint binary once so the subprocess tests exercise the
// real main() (walker skip + extra-file scanning), not just helper functions.
func buildTool(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "lint-wire-payload-shape")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build tool: %v\n%s", err, out)
	}
	return bin
}

// TestTreeResidentScratchIsSkipped proves a concurrent run's scratch offender
// left in a scanned dir (matching the reserved suffix) does NOT trip a real
// scan — the macOS-no-flock collision this change closes.
func TestTreeResidentScratchIsSkipped(t *testing.T) {
	bin := buildTool(t)
	root := t.TempDir()
	cliDir := filepath.Join(root, "internal", "cli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(cliDir, "_wireshape_demo_selftest_offender.go")
	if err := os.WriteFile(scratch, []byte(offenderSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	// One ordinary clean file, so the scan has a non-zero denominator: a scan
	// that examined nothing is refused (TestZeroScannedFilesRefuses), which is
	// a different claim from "the scratch file was skipped".
	clean := filepath.Join(cliDir, "clean.go")
	if err := os.WriteFile(clean, []byte("package cli\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "-root", root)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected clean exit (scratch must be skipped), got err=%v\n%s", err, out)
	}
	if !strings.Contains(string(out), "OK (1 files scanned") {
		t.Fatalf("expected OK output counting only the clean file, got:\n%s", out)
	}
}

// TestZeroScannedFilesRefuses proves the guard fails closed on a degenerate
// enumeration: a root in which no file falls under any contract's scan scope
// is "could not evaluate" (exit 2), never a green "OK (0 files scanned ...)".
func TestZeroScannedFilesRefuses(t *testing.T) {
	bin := buildTool(t)
	root := t.TempDir() // no contract scan dir exists

	cmd := exec.Command(bin, "-root", root)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("expected exit 2 on a scan that examined no files, got err=%v\n%s", err, out)
	}
	if strings.Contains(string(out), "lint-wire-payload-shape: OK") {
		t.Fatalf("a zero-file scan must not print the success line, got:\n%s", out)
	}
	if !strings.Contains(string(out), "scanned no files") {
		t.Fatalf("expected the refusal to name the empty scan, got:\n%s", out)
	}
}

// TestExtraFileFires proves an explicitly-fed offender (even one carrying the
// reserved scratch suffix) IS scanned and fires — so the selftest still proves
// the guard works.
func TestExtraFileFires(t *testing.T) {
	bin := buildTool(t)
	root := t.TempDir() // empty scan tree
	offender := filepath.Join(t.TempDir(), "x_selftest_offender.go")
	if err := os.WriteFile(offender, []byte(offenderSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "-root", root, "-extra-file", offender)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit (extra-file offender must fire), got OK:\n%s", out)
	}
	if !strings.Contains(string(out), "violation") {
		t.Fatalf("expected a violation report naming the offender, got:\n%s", out)
	}
}

// TestExtraFileViaEnv proves the LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES env var is
// honored (the Makefile selftests feed the offender that way).
func TestExtraFileViaEnv(t *testing.T) {
	bin := buildTool(t)
	root := t.TempDir()
	offender := filepath.Join(t.TempDir(), "y_selftest_offender.go")
	if err := os.WriteFile(offender, []byte(offenderSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "-root", root)
	cmd.Env = append(os.Environ(), "LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES="+offender)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit via env extra-file, got OK:\n%s", out)
	}
}
