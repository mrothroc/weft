package scripts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runStageBundledPackage drives the real staging script against a caller-owned
// output root. STAGE_BUNDLED_OUT_ROOT keeps every write inside outRoot, so a
// failed assertion can never dirty the repository's committed staged tree.
func runStageBundledPackage(t *testing.T, outRoot string) (string, int) {
	t.Helper()
	script, err := filepath.Abs("stage-bundled-package")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Env = append(os.Environ(), "STAGE_BUNDLED_OUT_ROOT="+outRoot)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	if err == nil {
		return output.String(), 0
	}
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("run stage-bundled-package: %v", err)
	}
	return output.String(), exit.ExitCode()
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// TestStageBundledPackagePreservesBuiltBinary is the restaging contract:
// staging after a build must keep the built runtime binary byte-identical,
// executable and with its own mtime, while still regenerating the asset half.
// Its inventory must match a run that never had a binary, because the runtime
// binary is intentionally exempt from the committed inventory.
func TestStageBundledPackagePreservesBuiltBinary(t *testing.T) {
	// Baseline: a fresh output root with no binary at all.
	baselineRoot := t.TempDir()
	if out, code := runStageBundledPackage(t, baselineRoot); code != 0 {
		t.Fatalf("baseline staging exited %d:\n%s", code, out)
	}
	baselineInventory, err := os.ReadFile(filepath.Join(baselineRoot, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}

	outRoot := t.TempDir()
	built := filepath.Join(outRoot, "staged", "weft-local", "bin", "weft-local")
	if err := os.MkdirAll(filepath.Dir(built), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(built, []byte("#!/bin/sh\nprintf '%s\\n' preserved-marker\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A distinctive mtime makes the stager's touch-normalisation detectable.
	distinct := time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := os.Chtimes(built, distinct, distinct); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(built)
	if err != nil {
		t.Fatal(err)
	}
	beforeSum := fileSHA256(t, built)

	output, code := runStageBundledPackage(t, outRoot)
	if code != 0 {
		t.Fatalf("preserving restaging exited %d:\n%s", code, output)
	}

	after, err := os.Stat(built)
	if err != nil {
		t.Fatalf("built binary missing after restaging: %v", err)
	}
	if after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("binary mode = %v, want %v", after.Mode().Perm(), before.Mode().Perm())
	}
	if after.Mode().Perm()&0o111 == 0 {
		t.Fatalf("binary is no longer executable: %v", after.Mode().Perm())
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("binary mtime = %v, want %v", after.ModTime(), before.ModTime())
	}
	if sum := fileSHA256(t, built); sum != beforeSum {
		t.Fatalf("binary sha256 = %s, want %s", sum, beforeSum)
	}

	marker, err := exec.Command(built).Output()
	if err != nil {
		t.Fatalf("preserved binary did not run: %v", err)
	}
	if got := strings.TrimSpace(string(marker)); got != "preserved-marker" {
		t.Fatalf("binary output = %q, want preserved-marker", got)
	}

	placeholder := filepath.Join(outRoot, "staged", "weft-local", "bin", "weft-local.placeholder")
	if _, err := os.Stat(placeholder); err != nil {
		t.Fatalf("staging did not write the placeholder %s: %v", placeholder, err)
	}

	preservedInventory, err := os.ReadFile(filepath.Join(outRoot, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(preservedInventory, baselineInventory) {
		t.Fatalf("inventory differs with a preserved binary:\nwith:    %s\nwithout: %s", preservedInventory, baselineInventory)
	}
}

// TestStageBundledPackageStagesWithoutBuiltBinary proves a fresh output root
// still stages normally.
func TestStageBundledPackageStagesWithoutBuiltBinary(t *testing.T) {
	outRoot := t.TempDir()
	output, code := runStageBundledPackage(t, outRoot)
	if code != 0 {
		t.Fatalf("stage-bundled-package exited %d for a fresh output root:\n%s", code, output)
	}
	placeholder := filepath.Join(outRoot, "staged", "weft-local", "bin", "weft-local.placeholder")
	if _, err := os.Stat(placeholder); err != nil {
		t.Fatalf("staging did not write the placeholder %s: %v", placeholder, err)
	}
	if _, err := os.Stat(filepath.Join(outRoot, "inventory.json")); err != nil {
		t.Fatalf("staging did not write inventory.json: %v", err)
	}
}

// TestStageBundledPackageRestoresBuiltBinaryOnFailure proves the EXIT trap: a
// restage that fails after the save and delete must put the built binary back.
// The collision guard is a deterministic failure that fires mid-staging.
func TestStageBundledPackageRestoresBuiltBinaryOnFailure(t *testing.T) {
	outRoot := t.TempDir()
	built := filepath.Join(outRoot, "staged", "weft-local", "bin", "weft-local")
	if err := os.MkdirAll(filepath.Dir(built), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(built, []byte("#!/bin/sh\nprintf '%s\\n' restored-marker\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	beforeSum := fileSHA256(t, built)

	offender := t.TempDir()
	if err := os.WriteFile(filepath.Join(offender, "task-lifecycle.md"), []byte("intentional collision\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("stage-bundled-package")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Env = append(os.Environ(),
		"STAGE_BUNDLED_OUT_ROOT="+outRoot,
		"STAGE_BUNDLED_SELFTEST_EXTRA_DOC_DIR="+offender,
	)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("collision guard did not fire:\n%s", output)
	}
	if _, err := os.Stat(built); err != nil {
		t.Fatalf("EXIT trap did not restore the built binary after a failed restage: %v\n%s", err, output)
	}
	if sum := fileSHA256(t, built); sum != beforeSum {
		t.Fatalf("restored binary sha256 = %s, want %s", sum, beforeSum)
	}
}
