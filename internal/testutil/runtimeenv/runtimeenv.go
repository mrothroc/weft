// Package runtimeenv isolates home, cache and runtime artifacts for a test package.
// Use Run from TestMain before starting fixtures or subprocesses. The gate-level
// real-home filesystem check lives in tools/check-runtime-isolation; this helper
// selects private locations without walking operator artifacts.
package runtimeenv

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"wefthq.dev/weft/internal/testutil/ownedtemp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// MarkerEnv identifies descendants of an isolated TestMain. It is an inheritance
// contract, not proof of path safety; bundled-cache resolution independently
// refuses test binaries missing both explicit cache/runtime locations. The Go-test
// namespace survives fixture scrubs of WEFT_* application configuration.
const MarkerEnv = "GO_WEFT_TEST_ISOLATED"

// Run owns a fresh HOME, bundled cache and runtime pool, always replacing any
// inherited WEFT_RUNTIME_DIR. An inherited operator selection is never created,
// written or removed here, and the caller's value is restored on return.
// Fixtures that need a specific root call SetRuntimeRoot or NewRuntimeRoot
// inside the test. Go caches are resolved before HOME changes. Environment and
// callback status are restored; only owned paths are removed. Descendants
// inherit MarkerEnv and run unchanged, including deliberate invalid HOME
// fixtures, and a marker descendant with an explicitly chosen runtime keeps
// that choice. Only the outermost Run owns setup, validation and cleanup.
// Worker keychain isolation (RunWorker) wraps the callback on every path,
// including a marker descendant, so a re-executed fixture never reaches the OS
// keychain.
func Run(run func() int) (code int) {
	inner := run
	run = func() int { return RunWorker(inner) }
	if os.Getenv(MarkerEnv) == "1" {
		return run()
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return failure(err)
	}
	legacy, err := runtimepath.Resolve("", home)
	if err != nil {
		return failure(err)
	}
	caches, err := goCacheLocations()
	if err != nil {
		return failure(err)
	}
	owned, releaseHome, err := ownedtemp.Create("weft-test-home-")
	if err != nil {
		return failure(err)
	}
	defer func() {
		if err := releaseHome(); err != nil {
			code = failure(err)
		}
	}()
	// Runtime destinations refuse symlink ancestors, including Darwin's /var alias.
	privateHome, err := filepath.EvalSymlinks(owned)
	if err != nil {
		return failure(err)
	}
	cache := filepath.Join(privateHome, ".weft", "cache", "bundled-plugins")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return failure(err)
	}
	// The runtime pool is always private: an inherited WEFT_RUNTIME_DIR is an
	// operator setting, and honoring it would run fixtures inside the operator's
	// real runtime root. Replace it and leave the inherited path untouched.
	pool, releasePool, err := ownedtemp.Create("weft-test-runtime-")
	if err != nil {
		return failure(err)
	}
	defer func() {
		if err := releasePool(); err != nil {
			code = failure(err)
		}
	}()
	privateRuntime, err := filepath.EvalSymlinks(pool)
	if err != nil {
		return failure(err)
	}
	selected := map[string]string{
		MarkerEnv: "1",
		"HOME":    privateHome, "USERPROFILE": privateHome,
		"WEFT_HOME": filepath.Join(privateHome, ".weft"), "WEFT_BUNDLED_PLUGIN_CACHE": cache,
		"GOCACHE": caches["GOCACHE"], "GOMODCACHE": caches["GOMODCACHE"],
		runtimepath.Env: privateRuntime,
		// An operator override is persistent host state, never a test fixture.
		runtimepath.AuthorityEnv: "",
	}
	// Register restoration before mutation so partial setup failures restore too.
	for key, value := range selected {
		previous, present := os.LookupEnv(key)
		defer func() {
			var err error
			if present {
				err = os.Setenv(key, previous)
			} else {
				err = os.Unsetenv(key)
			}
			if err != nil {
				code = failure(err)
			}
		}()
		if err := os.Setenv(key, value); err != nil {
			return failure(err)
		}
	}
	code = run()
	current, err := runtimepath.Current()
	if err != nil {
		return failure(err)
	}
	if current.Root == legacy.Root {
		return failure(fmt.Errorf("tests restored the invoking HOME's default runtime: %s", legacy.Root))
	}
	return code
}

func goCacheLocations() (map[string]string, error) {
	values := map[string]string{"GOCACHE": os.Getenv("GOCACHE"), "GOMODCACHE": os.Getenv("GOMODCACHE")}
	if values["GOCACHE"] != "" && values["GOMODCACHE"] != "" {
		return values, nil
	}
	// Query before HOME changes. Re-invoked fixtures with a replaced PATH reuse
	// the explicit caches captured by their parent and never reach this query.
	cmd := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE")
	// Ambient-query pattern from gotestenv: preserve paths/config without starting
	// a detached telemetry child or writing the operator's telemetry mode.
	cmd.Env = append(os.Environ(), "GO_TELEMETRY_CHILD=2")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("capture Go caches before HOME isolation: %w", err)
	}
	if err := json.Unmarshal(out, &values); err != nil {
		return nil, fmt.Errorf("decode Go caches: %w", err)
	}
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		if values[key] == "" {
			return nil, fmt.Errorf("capture Go caches: empty %s", key)
		}
	}
	return values, nil
}

func failure(err error) int {
	fmt.Fprintln(os.Stderr, "runtime isolation FAILED:", err)
	return 1
}
