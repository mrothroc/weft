package capstones

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAUCapstone observes AU's public contracts. Unit-only changes are named
// skips; existing behavior that passes the old binary is not regression proof.
func TestAUCapstone(t *testing.T) {
	if override := os.Getenv("WEFT_CAPSTONE_BINARY"); override != "" && !filepath.IsAbs(override) {
		t.Fatal("WEFT_CAPSTONE_BINARY must be absolute")
	}
	host := e2eutil.ResolveCapstoneBinary(t)
	e2eutil.AttributeBinary(t, host.Binary)
	f := e2eutil.NewCLIFixture(t, host.Binary)
	version := f.Run(t, "--version").Out
	t.Logf("linker attribution: %s; use cli.Version/developmentBuildRevision from build info, not native vcs.revision (linked-worktree stamps can name the ancestor checkout)", version)
	if os.Getenv("WEFT_CAPSTONE_BINARY") == "" {
		t.Log("fallback: reused TestMain's build via e2eutil.ResolveCapstoneBinary; no linker stamps were supplied, so revision attribution is unavailable")
	}
	for _, tc := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"releases", auReleases}, {"pagination", auPagination}, {"designs_filter", auDesignsFilter},
		{"init", auInit}, {"notifier", auNotifier}, {"freshness", auFreshness}, {"security", auSecurity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			defer func() { t.Logf("boundary wall time: %s", time.Since(start)) }()
			tc.run(t, host.Binary)
		})
	}
	auSentinels(t)
}
