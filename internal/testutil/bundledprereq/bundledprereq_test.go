package bundledprereq

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledcache"
)

func TestRequireMaterializedArtifactFailsOnEmptyCache(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	cacheRoot := bundledcache.OverrideRoot(cache)
	if err := os.Mkdir(cacheRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	spy := &prerequisiteSpy{TB: t}
	RequireMaterializedArtifact(spy, cache, "plugin.yaml")

	expected := filepath.Join(cacheRoot, "weft-local", "*", "plugin.yaml")
	if spy.skipped != "" || !strings.Contains(spy.failed, expected) || !strings.Contains(spy.failed, "make build") {
		t.Fatalf("empty cache: failure = %q, skip = %q, want failure naming %s and make build", spy.failed, spy.skipped, expected)
	}
}

type prerequisiteSpy struct {
	testing.TB
	failed  string
	skipped string
}

func (s *prerequisiteSpy) Fatal(args ...any)                 { s.failed = fmt.Sprint(args...) }
func (s *prerequisiteSpy) Fatalf(format string, args ...any) { s.failed = fmt.Sprintf(format, args...) }
func (s *prerequisiteSpy) Skip(args ...any)                  { s.skipped = fmt.Sprint(args...) }
func (s *prerequisiteSpy) Skipf(format string, args ...any)  { s.skipped = fmt.Sprintf(format, args...) }
func (s *prerequisiteSpy) SkipNow()                          { s.skipped = "SkipNow called" }

func TestCheckRuntimeBinaryMissingNamesMakeBuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weft-local")
	err := checkRuntimeBinary(path)
	if err == nil {
		t.Fatal("checkRuntimeBinary on a missing file: err = nil, want failure")
	}
	if !strings.Contains(err.Error(), "make build") {
		t.Errorf("message does not name `make build`: %v", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("message does not name the missing file %s: %v", path, err)
	}
}

func TestCheckRuntimeBinaryPresent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weft-local")
	if err := os.WriteFile(path, []byte("built bundled plugin binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkRuntimeBinary(path); err != nil {
		t.Fatalf("checkRuntimeBinary on a present file: %v", err)
	}
}

func TestCheckRuntimeBinaryDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weft-local")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkRuntimeBinary(path); err == nil {
		t.Fatal("checkRuntimeBinary on a directory: err = nil, want failure")
	}
}

func TestCheckRuntimeBinaryEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weft-local")
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkRuntimeBinary(path); err == nil || !strings.Contains(err.Error(), "make build") {
		t.Fatalf("checkRuntimeBinary on an empty file: err = %v, want a failure naming make build", err)
	}
}
