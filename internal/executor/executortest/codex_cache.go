package executortest

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// CodexCachePaths holds the expected cache leaves for a managed ad hoc launch.
type CodexCachePaths struct {
	GoBuild string
	Lint    string
}

// ManagedCodexCaches derives the cache leaves from the fixture's runtime root
// and the engine's observed TMPDIR, independently of its cache argv and env.
func ManagedCodexCaches(runtimeRoot, tempDir string) (CodexCachePaths, error) {
	allocation := filepath.Dir(tempDir)
	suffix, ok := strings.CutPrefix(filepath.Base(allocation), "weft-engine-")
	if !filepath.IsAbs(runtimeRoot) || filepath.Dir(allocation) != filepath.Join(runtimeRoot, "codex-engine-tmp") ||
		!ok || suffix == "" || tempDir != filepath.Join(allocation, "tmp") {
		return CodexCachePaths{}, fmt.Errorf("engine temp directory %q is not a private allocation under runtime root %q", tempDir, runtimeRoot)
	}
	return CodexCachePaths{GoBuild: filepath.Join(runtimeRoot, "codex-go-build"), Lint: filepath.Join(tempDir, "golangci-lint")}, nil
}

// OverrideArgs encodes the expected shell cache overrides, in launch order.
func (p CodexCachePaths) OverrideArgs() []string {
	goBuild, _ := json.Marshal(p.GoBuild)
	lint, _ := json.Marshal(p.Lint)
	return []string{
		"-c", "shell_environment_policy.set.GOCACHE=" + string(goBuild),
		"-c", "shell_environment_policy.set.GOLANGCI_LINT_CACHE=" + string(lint),
	}
}
