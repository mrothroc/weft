package mcp

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

// The fixture must build with the repository's own pin. A hard-coded older
// toolchain is absent from a gate host's module cache once the pin moves on,
// and an offline gate (GOPROXY=off, no DNS) cannot download it.
func TestDevelopmentBuildToolchainIsRepositoryPin(t *testing.T) {
	raw, err := os.ReadFile("../../go.work")
	if err != nil {
		t.Fatal(err)
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if work.Toolchain == nil || work.Go == nil {
		t.Fatal("go.work declares no go or toolchain directive; the control cannot be evaluated")
	}
	goVersion, toolchain := developmentBuildToolchain(t)
	if toolchain != work.Toolchain.Name || goVersion != work.Go.Version {
		t.Fatalf("fixture pin = go %s toolchain %s, want go.work's go %s toolchain %s", goVersion, toolchain, work.Go.Version, work.Toolchain.Name)
	}
}

// An unresolvable pin is a typed precondition that names the toolchain and
// carries the go command's own stderr, never an opaque exit status.
func TestPinnedGoUnavailableNamesToolchainAndStderr(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("go on PATH is required: %v", err)
	}
	// Offline, as on a gate host without network: the go command must refuse
	// from the module cache alone, so the test makes no network request.
	t.Setenv("GOPROXY", "off")
	const missing = "go1.0.0-weft-unavailable"
	_, _, err := resolvePinnedGo(t, missing)
	var unavailable *pinnedGoUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("err = %v (%T), want *pinnedGoUnavailableError", err, err)
	}
	if unavailable.Toolchain != missing || !strings.Contains(err.Error(), missing) {
		t.Fatalf("error does not name the missing toolchain %s: %v", missing, err)
	}
	if strings.TrimSpace(unavailable.Stderr) == "" || !strings.Contains(err.Error(), strings.TrimSpace(unavailable.Stderr)) {
		t.Fatalf("error does not carry the go command's stderr (%q): %v", unavailable.Stderr, err)
	}
}

func TestPinnedGoStderrIsBounded(t *testing.T) {
	long := strings.Repeat("x", 3*pinnedGoStderrLimit)
	got := boundedStderr([]byte(long))
	if len(got) > pinnedGoStderrLimit+64 {
		t.Fatalf("bounded stderr is %d bytes, limit %d", len(got), pinnedGoStderrLimit)
	}
	if !strings.Contains(got, "truncated") {
		t.Fatalf("truncation is not reported: %q", got[len(got)-80:])
	}
	if short := boundedStderr([]byte("go: short\n")); short != "go: short" {
		t.Fatalf("short stderr altered: %q", short)
	}
}
