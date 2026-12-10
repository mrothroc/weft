// Package bundledprereq checks that tests have the bundled weft-local binary
// and its materialized artifacts. `make build` stages the binary alongside
// the committed placeholder. `make stage-bundled-package` preserves an
// existing built binary.
package bundledprereq

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledcache"
)

// RuntimeBinaryRelativePath is the real (gitignored) plugin binary inside the
// staged bundled tree, relative to the repository root. The committed
// placeholder sits beside it as bin/weft-local.placeholder.
const RuntimeBinaryRelativePath = "internal/plugin/bundled/staged/weft-local/bin/weft-local"

// RequireMaterializedArtifact returns the sole versioned match for artifact
// in the cache selected by a nonempty WEFT_BUNDLED_PLUGIN_CACHE value.
func RequireMaterializedArtifact(t testing.TB, cache, artifact string) string {
	t.Helper()
	pattern := filepath.Join(bundledcache.OverrideRoot(cache), "weft-local", "*", artifact)
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob bundled plugin artifact %q: %v", pattern, err)
		return ""
	}
	if len(matches) == 0 {
		FailMissingArtifact(t, pattern)
		return ""
	}
	if len(matches) != 1 {
		t.Fatalf("expected one bundled plugin artifact matching %q, got %d: %v", pattern, len(matches), matches)
		return ""
	}
	return matches[0]
}

// FailMissingArtifact reports the expected path when the bundled prerequisite
// is absent from the staged tree, the embedded filesystem, or the cache.
func FailMissingArtifact(t testing.TB, expectedPath string) {
	t.Helper()
	t.Fatal(missingArtifact(expectedPath))
}

func missingArtifact(expectedPath string) error {
	return fmt.Errorf("bundled plugin artifact %q is missing: run `make build` (its stage-bundled-binary prerequisite stages the binary) before building or testing a host that embeds the bundled plugin", expectedPath)
}

// RequireRuntimeBinary fails the test when repositoryRoot does not contain the
// built bundled weft-local plugin binary. It names the missing file and the one
// command that stages it, and never builds the binary itself.
func RequireRuntimeBinary(t testing.TB, repositoryRoot string) {
	t.Helper()
	path := filepath.Join(repositoryRoot, filepath.FromSlash(RuntimeBinaryRelativePath))
	if err := checkRuntimeBinary(path); err != nil {
		t.Fatal(err)
	}
}

func checkRuntimeBinary(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return missingArtifact(path)
		}
		return fmt.Errorf("stat bundled plugin binary %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("bundled plugin binary %s is a directory; remove it and run `make build`", path)
	}
	if info.Size() == 0 {
		return fmt.Errorf("bundled plugin binary %s is empty; remove it and run `make build`", path)
	}
	return nil
}
