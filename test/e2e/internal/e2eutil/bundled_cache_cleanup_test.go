//go:build unix

package e2eutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const bundledCachePrefix = "weft-e2e-bundled-cache-"

// bundledCacheProbePackage and bundledCacheProbeTest select one small e2e
// package process that boots the real host through runWorkerTests and
// materializes the bundled cache under the harness's BundledCacheDir. The MCP
// initialize handshake forces the host to discover plugins; the bundled
// materializer then writes its cache root (the configured path's `-v2`
// sibling).
const (
	bundledCacheProbePackage = "./test/e2e/mcp"
	bundledCacheProbeTest    = "^TestMCP_Initialize$"
)

// TestE2EBundledCacheRemovedAfterRun proves the harness leaves no bundled cache
// entry behind in its temp directory. It runs one e2e package process to
// completion with a private TMPDIR and asserts (1) no entry named with the
// harness prefix survives, and (2) a materialized cache was actually observed
// while it ran, so the first assertion cannot pass vacuously.
//
// The host materializes the configured path's v2 sibling (see
// internal/plugin/bundled_cache.go). Removing only the configured base would
// leave `<base>-v2` behind forever; the harness now owns a parent directory
// and releases it, so both the base and its sibling live and die together.
func TestE2EBundledCacheRemovedAfterRun(t *testing.T) {
	manifest := os.Getenv(e2ehost.Env)
	if manifest == "" {
		var err error
		manifest, err = e2ehost.Build(FindRepoRoot(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
	}
	tmp := t.TempDir()

	cmd := exec.Command("go", "test", "-count=1", "-p=1", "-parallel=1",
		"-run", bundledCacheProbeTest, bundledCacheProbePackage)
	cmd.Dir = FindRepoRoot()
	cmd.Env = bundledCacheProbeEnv(tmp, manifest)
	var output strings.Builder
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	// Poll while the child owns the cache. The configured base or its v2
	// sibling existing at any point is the positive control; without it the
	// after-run assertion would pass for a run that never touched the cache.
	materialized := false
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		if bundledCacheMaterialized(tmp) {
			materialized = true
		}
		select {
		case err := <-exited:
			if err != nil {
				t.Fatalf("e2e package process failed: %v\n%s", err, output.String())
			}
			if leftovers := bundledCacheEntries(tmp); len(leftovers) != 0 {
				t.Fatalf("bundled cache entries remain in the private TMPDIR after the run: %v\n%s", leftovers, output.String())
			}
			if !materialized {
				t.Fatalf("the harness never materialized the bundled cache under %s; the cleanup assertion would pass vacuously\n%s", tmp, output.String())
			}
			return
		case <-ticker.C:
		}
	}
}

// bundledCacheProbeEnv builds the child environment: its own private TMPDIR so
// this process can observe the harness's cache, the selected host manifest so
// the harness does not rebuild the host, and no inherited isolation so the
// child creates its own. It drops the inherited bundled-cache/runtime overrides
// so the child's harness configures its own.
func bundledCacheProbeEnv(tmp, manifest string) []string {
	drop := map[string]bool{
		"TMPDIR":                    true,
		e2ehost.Env:                 true,
		runtimeenv.MarkerEnv:        true,
		"WEFT_RUNTIME_DIR":          true,
		"WEFT_ADHOC_AUTHORITY_ROOT": true,
		"WEFT_BUNDLED_PLUGIN_CACHE": true,
		"WEFT_HOME":                 true,
	}
	env := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if drop[key] {
			continue
		}
		env = append(env, entry)
	}
	return append(env,
		"TMPDIR="+tmp,
		e2ehost.Env+"="+manifest,
		runtimeenv.MarkerEnv+"=0",
		"WEFT_NO_KEYCHAIN=1",
	)
}

// bundledCacheEntries returns the names directly under tmp that begin with the
// harness prefix, sorted by ReadDir order.
func bundledCacheEntries(tmp string) []string {
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), bundledCachePrefix) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// bundledCacheMaterialized reports whether the harness has materialized a
// bundled cache under tmp. Before the parent-directory change the v2 sibling
// sits directly in tmp; afterwards it is nested one level down inside the owned
// parent. Both layouts are recognised so the same test observes the positive
// control on either side of the fix.
func bundledCacheMaterialized(tmp string) bool {
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, bundledCachePrefix) {
			continue
		}
		if strings.HasSuffix(name, "-v2") {
			return true
		}
		if !entry.IsDir() {
			continue
		}
		nested, err := os.ReadDir(filepath.Join(tmp, name))
		if err != nil {
			continue
		}
		for _, child := range nested {
			if strings.HasSuffix(child.Name(), "-v2") {
				return true
			}
		}
	}
	return false
}
