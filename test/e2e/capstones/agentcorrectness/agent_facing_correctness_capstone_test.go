package agentcorrectness

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAgentFacingCorrectnessCapstone scripts the real local MCP agent surface.
// Empty-owner legacy diagnostics remain at their reviewed unit/service seams:
// TestClaim_StaleEmptyClaimDiagnostic, TestTaskService_StaleEmptyClaimDiagnostics,
// and TestRelease_RecoversStuckEmptyClaim. Public import synthesizes an owner;
// this test does not inject malformed state, dispatch a worker, or claim that arm.
func TestAgentFacingCorrectnessCapstone(t *testing.T) {
	if override := os.Getenv("WEFT_CAPSTONE_BINARY"); override != "" && !filepath.IsAbs(override) {
		t.Fatal("capstone binary override must be absolute")
	}
	host := acResolveBinary(t)
	repo := host.repo
	if override := os.Getenv("WEFT_CAPSTONE_SOURCE_ROOT"); override != "" {
		if !filepath.IsAbs(override) {
			t.Fatal("source root override must be absolute")
		}
		repo = override
	}
	info, err := buildinfo.ReadFile(host.binary)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := os.ReadFile(filepath.Join(host.repo, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pin), "toolchain "+info.GoVersion) {
		t.Fatalf("binary_toolchain_mismatch: built=%s", info.GoVersion)
	}
	data, err := os.ReadFile(host.binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("binary=%s sha256=%x toolchain=%s settings=%v (TestMain raw builds may omit linker revision)", host.binary, sha256.Sum256(data), info.GoVersion, info.Settings)
	// #nosec G703 -- independent manifest oracle under the operator-selected absolute source tree, never MCP input.
	manifestBytes, err := os.ReadFile(filepath.Join(repo, "plugins", "weft-local", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
	}
	if err := yaml.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Name != "weft-local" || manifest.Version == "" {
		t.Fatal("independent serving manifest missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 320*time.Second)
	defer cancel()
	scenarios := []struct {
		name  string
		limit time.Duration
		run   func(*testing.T, acFixture)
	}{
		{"agent_workflow", 90 * time.Second, acAgentWorkflow},
		{"store_selection", 45 * time.Second, acStoreSelection},
		{"installed_skills", 45 * time.Second, func(t *testing.T, f acFixture) { acInstalledSkills(t, f, repo) }},
		{"process_cleanup", 30 * time.Second, acCleanupControls},
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			work, cancelWork := context.WithTimeout(ctx, s.limit)
			defer cancelWork()
			f := acNewFixture(t, host.binary, work)
			f.version = manifest.Version
			if s.name == "agent_workflow" {
				t.Logf("selected host --version: %s", strings.TrimSpace(f.cli(t, "--version")))
			}
			s.run(t, f)
		})
	}
}
func acCleanupControls(t *testing.T, f acFixture) {
	for _, mode := range []string{"success", "fixture_failure", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			m := acStartMCP(t, f)
			r := m.agentCall(t, "projects", map[string]any{"action": "list"})
			if r.bad {
				t.Fatalf("cleanup fixture: %v", r.value)
			}
			m.capturePlugin(t)
			fixtureErr := errors.New("expected fixture failure after initialized server")
			operation := func() error {
				defer m.process.finish(t) // The same teardown runs on success, returned failure and timeout.
				switch mode {
				case "fixture_failure":
					return fixtureErr
				case "timeout":
					// Expire only after the served-call barrier, without a sleep or racing a timer.
					expired, cancel := context.WithDeadline(f.ctx, time.Now().Add(-time.Second))
					defer cancel()
					_, err := m.request(expired, "tools/list", map[string]any{})
					return err
				default:
					return nil
				}
			}
			got := operation()
			var want error
			if mode == "fixture_failure" {
				want = fixtureErr
			}
			if mode == "timeout" {
				want = context.DeadlineExceeded
			}
			if !errors.Is(got, want) {
				t.Fatalf("cleanup control %s: got %v want %v", mode, got, want)
			}

			m.process.finish(t)
		})
	}
}

// Resolve the same TestMain-built binary used by other isolated capstones.
func acResolveBinary(t *testing.T) struct{ binary, repo string } {
	t.Helper()
	host := e2eutil.ResolveCapstoneBinary(t)
	return struct{ binary, repo string }{host.Binary, host.Repo}
}
