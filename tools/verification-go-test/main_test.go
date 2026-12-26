package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	// The gate fixture re-execs this binary as the wrapper and its copied Go shim.
	if os.Getenv("VERIFICATION_WRAPPER_FIXTURE") == "1" {
		entry(nil) // The miniature toolchain fixture has no repository lint inputs.
	}
	os.Exit(runtimeenv.Run(m.Run))
}

func TestRunStagesBeforeDelegatingTestArguments(t *testing.T) {
	for _, separator := range [][]string{nil, {"--"}} {
		want := []string{"test", "-v", "-run", "TestA|TestB", "./internal/cli"}
		args := append(separator, want...)
		var stderr bytes.Buffer
		staged := false
		status := run("verification-go-test", args, &stderr, nil, func(io.Writer) error { return nil }, func() error {
			staged = true
			return nil
		}, func(got []string) int {
			if !staged || !slices.Equal(got, want) {
				t.Errorf("run Go with %q after staging=%t, want %q after staging", got, staged, want)
			}
			return 7
		})
		if status != 7 || stderr.Len() != 0 {
			t.Errorf("run(%q) = %d, stderr=%q, want delegated status 7", args, status, stderr.String())
		}
	}
}

func TestRunDelegatesShimInvocationsWithoutStaging(t *testing.T) {
	for _, name := range []string{"go", "go.exe"} {
		args := []string{"build", "-o", "fixture binary", "./cmd/weft"}
		var stderr bytes.Buffer
		status := run(filepath.Join("shim", name), args, &stderr, nil, func(io.Writer) error {
			t.Fatal("a nested Go shim must not run the build-toolchain preflight")
			return nil
		}, func() error {
			t.Fatal("a nested Go build must not stage the plugin again")
			return nil
		}, func(got []string) int {
			if !slices.Equal(got, args) {
				t.Errorf("delegated %q, want %q", got, args)
			}
			return 7
		})
		if status != 7 || stderr.Len() != 0 {
			t.Errorf("shim run = %d, stderr=%q, want delegated status 7", status, stderr.String())
		}
	}
}

func TestRunRejectsInvalidArgumentsBeforeStaging(t *testing.T) {
	for _, args := range [][]string{nil, {"--"}, {"--", "build"}} {
		var stderr bytes.Buffer
		status := run("verification-go-test", args, &stderr, nil, func(io.Writer) error {
			t.Fatal("ran the preflight for invalid arguments")
			return nil
		}, func() error {
			t.Fatal("staged the plugin for invalid arguments")
			return nil
		}, func([]string) int {
			t.Fatal("delegated invalid arguments")
			return 0
		})
		if status != 2 || !strings.Contains(stderr.String(), "verification-go-test -- test") {
			t.Errorf("run(%q) = %d, stderr=%q, want usage error", args, status, stderr.String())
		}
	}
}

func TestRunReportsStagingFailure(t *testing.T) {
	var stderr bytes.Buffer
	status := run("verification-go-test", []string{"--", "test"}, &stderr, nil, func(io.Writer) error { return nil }, func() error {
		return errors.New("fixture staging error")
	}, func([]string) int {
		t.Fatal("delegated after staging failed")
		return 0
	})
	if status != 1 || !strings.Contains(stderr.String(), "build test binaries with make: fixture staging error") {
		t.Errorf("run() = %d, stderr=%q, want staging error", status, stderr.String())
	}
}

// TestRunRefusesToolchainMismatchBeforeStaging exercises the REAL
// internal/scripts/check-build-toolchain against a fake go first on PATH whose
// version differs from the workspace pin. The gate must refuse before make
// build, naming both versions and the remedy.
func TestRunRefusesToolchainMismatchBeforeStaging(t *testing.T) {
	root := repoRoot(t)
	t.Chdir(root)
	isolateGo(t)
	pin := runtime.Version()
	build := bumpPatch(t, pin)
	seedSupportWindowCache(t, pin)
	installFakeGo(t, pin, build)

	var stderr bytes.Buffer
	staged := false
	status := run("verification-go-test", []string{"--", "test", "./..."}, &stderr, nil, prepareBuildToolchain,
		func() error {
			staged = true
			return nil
		},
		func([]string) int {
			t.Fatal("delegated after an exact-pin refusal")
			return 0
		})
	if status == 0 {
		t.Fatalf("run() = 0, want nonzero for build Go %s vs pin %s; stderr=%q", build, pin, stderr.String())
	}
	if staged {
		t.Errorf("staged after an exact-pin refusal; stderr=%q", stderr.String())
	}
	message := stderr.String()
	for _, want := range []string{build, pin, "fix:"} {
		if !strings.Contains(message, want) {
			t.Errorf("stderr missing %q:\n%s", want, message)
		}
	}
}

// TestRunProceedsWithPinnedToolchain proves the real preflight accepts the
// workspace pin and only then stages and delegates.
func TestRunProceedsWithPinnedToolchain(t *testing.T) {
	root := repoRoot(t)
	t.Chdir(root)
	isolateGo(t)
	pin := runtime.Version()
	seedSupportWindowCache(t, pin)
	installFakeGo(t, pin, pin)

	var stderr bytes.Buffer
	staged := false
	status := run("verification-go-test", []string{"--", "test"}, &stderr, nil, prepareBuildToolchain,
		func() error {
			staged = true
			return nil
		},
		func([]string) int {
			if !staged {
				t.Errorf("delegated without staging")
			}
			return 7
		})
	if status != 7 {
		t.Errorf("run() = %d, want delegated status 7; stderr=%q", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "check-build-toolchain: OK") {
		t.Errorf("stderr missing accepted preflight line:\n%s", stderr.String())
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func isolateGo(t *testing.T) {
	t.Helper()
	for _, name := range []string{"HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GOENV", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "")
	t.Setenv("GOTOOLCHAIN", "auto")
}

func bumpPatch(t *testing.T, pin string) string {
	t.Helper()
	fields := strings.Split(strings.TrimPrefix(pin, "go"), ".")
	if len(fields) != 3 {
		t.Fatalf("unexpected pin %q", pin)
	}
	patch, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("parse pin %q: %v", pin, err)
	}
	return fmt.Sprintf("go%s.%s.%d", fields[0], fields[1], patch+1)
}

func pinSeries(t *testing.T, pin string) (int, int) {
	t.Helper()
	fields := strings.Split(strings.TrimPrefix(pin, "go"), ".")
	if len(fields) < 2 {
		t.Fatalf("unexpected pin %q", pin)
	}
	major, err := strconv.Atoi(fields[0])
	if err != nil {
		t.Fatalf("parse pin major %q: %v", pin, err)
	}
	minor, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("parse pin minor %q: %v", pin, err)
	}
	return major, minor
}

// seedSupportWindowCache gives check-build-toolchain valid cached evidence so
// the exact-pin check runs without network.
func seedSupportWindowCache(t *testing.T, pin string) {
	t.Helper()
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	major, minor := pinSeries(t, pin)
	previous := fmt.Sprintf("go%d.%d.1", major, minor-1)
	envelope := map[string]any{
		"version":    1,
		"source":     "https://go.dev/dl/?mode=json",
		"fetched_at": time.Now().Unix(),
		"releases": []map[string]any{
			{"version": pin, "stable": true},
			{"version": previous, "stable": true},
		},
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode support-window cache: %v", err)
	}
	dir := filepath.Join(cacheHome, "weft", "go-support-window")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create support-window cache dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "v1.json"), encoded, 0o600); err != nil {
		t.Fatalf("write support-window cache: %v", err)
	}
}

func installFakeGo(t *testing.T, pin, version string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fake root", "bin")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "env GOROOT") test "$GOTOOLCHAIN" = "%s" || exit 2; dirname "$(dirname "$0")" ;;
  "env GOWORK") echo "off" ;;
  "mod edit") echo "toolchain %s" ;;
  "env GOVERSION") echo "%s" ;;
  *) echo "fake go: unsupported invocation: $*" >&2; exit 1 ;;
esac
`, pin, pin, version)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestPinnedConsumerCommands(t *testing.T) {
	for _, argv := range [][]string{{"make", "-s", "build"}, {"go", "test", "-json", "-count=1", "-p=1", "-parallel=1", "-timeout=1m", "./b"}} {
		ready, staged, delegated := false, false, false
		rc := run("wrapper", append([]string{"--", "pinned"}, argv...), io.Discard, nil, func(io.Writer) error { ready = true; return nil }, func() error { staged = ready; return nil }, func(args []string) int { delegated = ready && slices.Equal(args, argv[1:]); return 0 })
		if rc != 0 || staged != (argv[0] == "make") || delegated != (argv[0] == "go") {
			t.Errorf("pinned %v: %d %v %v", argv, rc, staged, delegated)
		}
	}
}
