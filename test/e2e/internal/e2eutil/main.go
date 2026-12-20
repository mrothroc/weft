package e2eutil

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/ownedtemp"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

var BinaryPath string

// HeadBinary selects the test-built host for ordinary e2e helpers.
func HeadBinary(t testing.TB, helper string) string {
	t.Helper()
	if override := os.Getenv("WEFT_CAPSTONE_BINARY"); override != "" && filepath.Clean(override) != filepath.Clean(BinaryPath) {
		t.Fatalf("%s: test-built binary %q differs from WEFT_CAPSTONE_BINARY %q; pass the selected binary explicitly",
			helper, BinaryPath, override)
	}
	return BinaryPath
}

func selectedBinary() string {
	if override := os.Getenv("WEFT_CAPSTONE_BINARY"); override != "" {
		return override
	}
	return BinaryPath
}

// bundledCacheDir is the per-test-run bundled plugin cache root. It must be
// unique per `go test` process: the materializer keys cache validity on the
// embedded binary's checksum under a static manifest version, so two
// concurrent test runs built from different checkouts (e.g. parallel agent
// worktrees) sharing one cache root evict and re-extract each other's
// binaries. A host that execs the cached binary mid-swap fails its plugin
// handshake (plugin_eof) and boots without the SDLC provider, which surfaced
// as nondeterministic e2e failures (error-text tool responses, nil fields,
// dep counts of 0). See internal/plugin/AGENTS.md: tests must isolate the
// cache.
var BundledCacheDir string

// RunTests owns its isolated cache and any fallback binary it builds itself,
// and runs the whole test process under runtimeenv.Run. HOME, WEFT_HOME and
// WEFT_BUNDLED_PLUGIN_CACHE therefore point at runtimeenv's private, per-run
// directories for the test process itself — not only for the subprocesses
// handed BuildTestEnv — so no test reaches the invoking user's real home.
// runtimeenv removes the owned paths on normal return. Listing tests must not
// build a host or start any fixture subprocesses.
func RunTests(m *testing.M) {
	// The watchdog is this same test binary re-invoked with a sentinel env var;
	// detect it BEFORE any flag handling or host build so it does no work
	// beyond reaping the daemons the test process recorded. See watchdog.go.
	if os.Getenv(watchdogSentinelEnv) != "" {
		watchdogMain()
		return
	}
	// A listing run enters no isolation: it builds no host and starts no
	// fixtures, so runtimeenv owns nothing to clean.
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		os.Exit(m.Run())
	}
	os.Exit(runtimeenv.Run(func() int { return runTests(m) }))
}

func runTests(m *testing.M) int {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		return m.Run()
	}
	return runtimeenv.RunWorker(func() int { return runWorkerTests(m) })
}

func runWorkerTests(m *testing.M) int {
	if err := verifyCapstoneOverride(os.Getenv("WEFT_CAPSTONE_BINARY")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// These fixtures boot development hosts with no stampable provenance.
	// These paths no longer exercise the freshness guard.
	if err := os.Setenv("WEFT_MCP_DISABLE_STALENESS_CHECK", "1"); err != nil {
		panic(err)
	}

	cacheParent, releaseCache, err := ownedtemp.Create("weft-e2e-bundled-cache-")
	if err != nil {
		panic("failed to create bundled cache parent: " + err.Error())
	}
	// Release the owned parent on every exit path. The configured cache path
	// lives inside it so its versioned sibling (`<path>-v2`), which the host
	// materializes, is removed with the parent. A killed process leaves the
	// parent to ownedtemp's next sweep. See internal/plugin/bundled_cache.go:
	// an explicit WEFT_BUNDLED_PLUGIN_CACHE selects its v2 sibling.
	defer func() {
		if err := releaseCache(); err != nil {
			fmt.Fprintln(os.Stderr, "failed to remove bundled cache parent: "+err.Error())
		}
	}()
	// BundledCacheDir keeps its meaning: the path passed as
	// WEFT_BUNDLED_PLUGIN_CACHE to fixture subprocesses.
	BundledCacheDir = filepath.Join(cacheParent, "cache")
	if err := os.Mkdir(BundledCacheDir, 0700); err != nil {
		panic("failed to create bundled cache dir: " + err.Error())
	}

	// Only fallback builds belong to this package. The runner retains and removes
	// its shared host after all package processes exit, including failed tests.
	tmpDir := ""
	manifest := os.Getenv(e2ehost.Env)
	if manifest == "" {
		tmpDir, err = os.MkdirTemp("", "weft-e2e-*")
		if err == nil {
			manifest, err = e2ehost.Build(FindRepoRoot(), tmpDir)
		}
	}
	if err == nil {
		BinaryPath, err = e2ehost.Resolve(manifest, FindRepoRoot())
	}
	if err != nil {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
		// The owned cache parent is released by the defer above.
		panic("failed to acquire E2E host: " + err.Error())
	}

	// Start the watchdog before any daemon can be spawned, so every group the
	// harness records is reaped even if a `go test -timeout` panic skips
	// t.Cleanup. On the clean path it is stopped after m.Run().
	stopWatchdog := startWatchdog()

	code := m.Run()
	stopWatchdog()
	if tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	// The owned cache parent is released by the defer above.
	return code
}

// buildTestEnv creates a properly isolated environment for test subprocesses.
// It starts with the current environment, deduplicates vars, sets HOME to dir
// (isolating ~/.weft/session.json between tests), sets WEFT_DB, and applies
// any extra overrides. Later values override earlier ones.
func BuildTestEnv(dir, dbPath string, extra ...string) []string {
	envMap := make(map[string]string)
	for _, e := range os.Environ() {
		k, v, _ := strings.Cut(e, "=")
		envMap[k] = v
	}
	envMap["HOME"] = dir
	// Runtime pools are private to the fixture unless explicitly selected.
	envMap["WEFT_RUNTIME_DIR"] = ""
	if runtime.GOOS == "windows" {
		// On Windows, os.UserHomeDir() checks USERPROFILE first, then
		// HOMEDRIVE+HOMEPATH, and only then HOME. Set all of them to
		// ensure session file isolation in tests.
		envMap["USERPROFILE"] = dir
		envMap["HOMEDRIVE"] = filepath.VolumeName(dir)
		envMap["HOMEPATH"] = strings.TrimPrefix(dir, filepath.VolumeName(dir))
	}
	envMap["WEFT_DB"] = dbPath
	envMap["WEFT_NO_KEYCHAIN"] = "1"
	bundledCacheProvided := false
	for _, e := range extra {
		k, _, _ := strings.Cut(e, "=")
		if k == "WEFT_BUNDLED_PLUGIN_CACHE" {
			bundledCacheProvided = true
			break
		}
	}
	if !bundledCacheProvided {
		// Bundled plugins must materialize outside the project repo (HOME points
		// at dir for session isolation, so the default $HOME/.weft/cache root
		// would dirty the repo and trip release_shipped's git_state gate) AND
		// outside any path shared with concurrent test runs — bundledCacheDir is
		// unique per test run; see its declaration for the cache-thrash race a
		// shared root causes.
		envMap["WEFT_BUNDLED_PLUGIN_CACHE"] = BundledCacheDir
	}
	// Clear cloud defaults so E2E tests don't hit real services or open browsers.
	// Tests that need cloud features set WEFT_API_URL explicitly via extra env.
	envMap["WEFT_API_URL"] = ""
	envMap["WEFT_API_TOKEN"] = ""
	envMap["WEFT_AUTH_TOKEN"] = ""
	for _, e := range extra {
		k, v, _ := strings.Cut(e, "=")
		envMap[k] = v
	}
	result := make([]string, 0, len(envMap))
	for k, v := range envMap {
		result = append(result, k+"="+v)
	}
	return runtimeenv.WorkerEnv(result)
}

func verifyCapstoneOverride(binary string) error {
	if binary == "" {
		return nil
	}
	if !filepath.IsAbs(binary) {
		return fmt.Errorf("WEFT_CAPSTONE_BINARY must be absolute")
	}
	if err := e2ehost.VerifyBinary(binary); err != nil {
		return fmt.Errorf("verify WEFT_CAPSTONE_BINARY: %w", err)
	}
	return nil
}

// findRepoRoot walks up from the current directory to find the repository root
// (identified by the presence of go.mod).
func FindRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		panic("failed to get working directory: " + err.Error())
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("could not find repository root (no go.mod found)")
		}
		dir = parent
	}
}
