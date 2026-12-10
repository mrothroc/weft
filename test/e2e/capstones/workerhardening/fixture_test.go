//go:build darwin || linux

package workerhardening

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/e2ehost"
)

// Refuse unisolated paths before inspecting any runtime directory. Owner-package
// companions repeat this check at their boundary before starting a provider.
func assertHardeningInfrastructure(t *testing.T) {
	t.Helper()
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" {
		t.Fatal("capstone requires the isolated TestMain bootstrap")
	}
	temporary := os.TempDir()
	canonical, err := filepath.EvalSymlinks(temporary)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE"} {
		path := os.Getenv(key)
		inside := false
		for _, base := range []string{temporary, canonical} {
			relative, err := filepath.Rel(base, path)
			if err == nil && relative != "." && filepath.IsLocal(relative) {
				inside = true
			}
		}
		if !inside {
			t.Fatalf("%s is not a private temporary bootstrap path", key)
		}
		info, err := hardeningStat(filepath.Clean(path))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("%s must be a private directory with mode 0700", key)
		}
	}
	if os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("invalid isolated home bootstrap")
	}
}

// The parent supplies validated private fixture paths. Anchor each operation to
// its parent directory so the access cannot escape through a raced final link.
func hardeningReadFile(path string) ([]byte, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Content/result errors are authoritative; root close is cleanup only.
	return files.ReadFile(filepath.Base(path))
}

func hardeningWriteFile(path string, data []byte, mode os.FileMode) error {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve the write result; root close is cleanup only.
	return files.WriteFile(filepath.Base(path), data, mode)
}

func hardeningStat(path string) (os.FileInfo, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Preserve the stat result; root close is cleanup only.
	return files.Stat(filepath.Base(path))
}

// Measurements include fixture cleanup and waited descendants. Phase intervals
// nest (Composed includes its child setup/teardown); never sum nested intervals.
// The large Check
// ceiling is observational only; the enforced limit is the flat serial package
// timeout (SERIAL_TEST_TIMEOUT).
func hardeningCost(t *testing.T) func() {
	t.Helper()
	began := time.Now()
	var teardown time.Time
	cpu, err := e2ehost.StartCPUCost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !teardown.IsZero() {
			t.Logf("cost_phase test=%q phase=teardown wall_seconds=%.6f", t.Name(), time.Since(teardown).Seconds())
		}
		cost, err := cpu.Check(time.Duration(1<<63 - 1))
		if err != nil {
			t.Error(err)
		}
		t.Logf("cost_total test=%q baseline=%t wall_seconds=%.6f cpu_seconds=%.6f", t.Name(), os.Getenv("GO_WORKER_HARDENING_COST_BASELINE") == "1", time.Since(began).Seconds(), cost.Seconds())
	})
	return func() { teardown = time.Now() }
}

func hardeningPhase(t *testing.T, phase string) func() {
	t.Helper()
	began := time.Now()
	return func() {
		t.Logf("cost_phase test=%q phase=%s wall_seconds=%.6f", t.Name(), phase, time.Since(began).Seconds())
	}
}
