package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

// TestRunnerIsolatesTestProcessHome guards that e2eutil.RunTests places the e2e
// test process itself — not only the subprocesses handed BuildTestEnv — under
// runtimeenv.Run's private HOME and bundled cache. Without it, a test that
// reads os.Getenv("HOME") directly reaches the invoking operator's real home,
// and the owned paths are never cleaned on the runner's exit path.
func TestRunnerIsolatesTestProcessHome(t *testing.T) {
	if got := os.Getenv(runtimeenv.MarkerEnv); got != "1" {
		t.Fatalf("test process %s = %q, want \"1\": RunTests did not enter runtimeenv.Run", runtimeenv.MarkerEnv, got)
	}
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("test process HOME is empty")
	}
	// runtimeenv.Run owns an os.MkdirTemp("", "weft-test-home-*") directory and
	// EvalSymlinks's it; the basename survives that resolution.
	if !strings.HasPrefix(filepath.Base(home), "weft-test-home-") {
		t.Fatalf("test process HOME = %q, want a runtimeenv-owned weft-test-home-* directory", home)
	}
	weftHome := filepath.Join(home, ".weft")
	if got := os.Getenv("WEFT_HOME"); got != weftHome {
		t.Fatalf("test process WEFT_HOME = %q, want %q", got, weftHome)
	}
	cache := filepath.Join(weftHome, "cache", "bundled-plugins")
	if got := os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE"); got != cache {
		t.Fatalf("test process WEFT_BUNDLED_PLUGIN_CACHE = %q, want %q", got, cache)
	}
}
