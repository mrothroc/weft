package cliartifact

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnrollmentFixtureRetry(t *testing.T) {
	t.Setenv("GO_WEFT_CLI_GO_LOCK", "")
	var fixture enrollmentFixture
	var failedDir string
	_, err := fixture.acquire(EnrollmentOverlay, func(dir string) (string, error) {
		failedDir = dir
		source, path := filepath.Join(dir, "invalid.go"), filepath.Join(dir, "fixture")
		if err := os.WriteFile(source, []byte("package main\nfunc broken("), 0600); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte("partial output"), 0600); err != nil {
			return "", err
		}
		out, err := RunFixtureCompile(OwnedGoCommand(t, t.Context(), "build", "-o", path, source))
		if err == nil || !strings.Contains(string(out), "syntax error") {
			t.Fatalf("failed build did not reach the compiler: %v %s", err, out)
		}
		return path, err
	})
	if err == nil || failedDir == "" || fixture.path != "" {
		t.Fatalf("failed build published %q: %v", fixture.path, err)
	}
	if _, err := os.Stat(failedDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed build workspace survived: %v", err)
	}
	path, err := fixture.acquire(EnrollmentOverlay, func(dir string) (string, error) {
		if dir == failedDir {
			t.Fatal("retry reused failed build workspace")
		}
		source, path := filepath.Join(dir, "valid.go"), filepath.Join(dir, "fixture")
		if err := os.WriteFile(source, []byte("package main\nfunc main() {}\n"), 0600); err != nil {
			return "", err
		}
		if out, err := RunFixtureCompile(OwnedGoCommand(t, t.Context(), "build", "-o", path, source)); err != nil {
			t.Fatalf("retry build: %v %s", err, out)
		}
		return path, nil
	})
	if err != nil || path == "" {
		t.Fatalf("retry failed: %q %v", path, err)
	}
	if got, err := fixture.acquire(EnrollmentOverlay, func(string) (string, error) {
		t.Fatal("ready fixture rebuilt")
		return "", nil
	}); err != nil || got != path {
		t.Fatalf("ready fixture: %q %v", got, err)
	}
}
