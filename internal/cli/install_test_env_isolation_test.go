package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWithInstallTestEnv_RestoresHomeAndKeepsGoCachesOutsideSandbox guards the
// leak fixed alongside it: withInstallTestEnv used to move HOME with
// os.Setenv and rely on the caller invoking the returned cleanup to put it
// back. os.Setenv is process-global and Go runs one test binary per package,
// so the three callers that discarded cleanup left HOME pointing at a sandbox
// that t.TempDir had already removed. A later test in this package shelling
// out to `go build` then recreated that path (GOPATH defaults to $HOME/go)
// and filled it with a ~435 MB module cache no cleanup owned — 291 orphaned
// trees totalling 96.7 GB were measured on one developer machine.
//
// The subtest deliberately DISCARDS cleanup, reproducing exactly what the
// offending callers do. The outer test then asserts HOME came back anyway.
func TestWithInstallTestEnv_RestoresHomeAndKeepsGoCachesOutsideSandbox(t *testing.T) {
	realHome := os.Getenv("HOME")
	if realHome == "" {
		t.Skip("HOME unset in this environment")
	}

	var sandbox string
	t.Run("sandboxed", func(t *testing.T) {
		_, dir, _ := withInstallTestEnv(t) //nolint:dogsled // discarding cleanup is the point
		sandbox = dir

		if got := os.Getenv("HOME"); got != dir {
			t.Fatalf("HOME inside the sandbox = %q, want the sandbox dir %q", got, dir)
		}

		// GOPATH/GOMODCACHE/GOCACHE must be set and must NOT resolve under the
		// sandbox: a `go` subprocess writing there produces a tree that
		// outlives t.TempDir's cleanup.
		for _, key := range []string{"GOPATH", "GOMODCACHE", "GOCACHE"} {
			v := os.Getenv(key)
			if v == "" {
				t.Errorf("%s is unset inside the sandbox; a go subprocess would default it under HOME", key)
				continue
			}
			if underSandbox(v, dir) {
				t.Errorf("%s = %q resolves under the sandbox %q; a go subprocess would leak a module cache there", key, v, dir)
			}
		}
	})

	if got := os.Getenv("HOME"); got != realHome {
		t.Fatalf("HOME was not restored after the subtest: got %q, want %q (sandbox was %q)", got, realHome, sandbox)
	}
}

// underSandbox reports whether path lies within dir, comparing cleaned paths so
// a shared prefix between sibling directories is not mistaken for containment.
func underSandbox(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
