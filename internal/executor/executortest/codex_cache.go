package executortest

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// CodexCachePaths holds the expected cache leaves for a managed ad hoc launch.
type CodexCachePaths struct {
	GoBuild       string
	Lint          string
	Temp, Runtime string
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
	return CodexCachePaths{Temp: tempDir, Runtime: runtimeRoot, GoBuild: filepath.Join(runtimeRoot, "codex-go-build"), Lint: filepath.Join(tempDir, "golangci-lint")}, nil
}

// OverrideArgs encodes the expected shell cache overrides, in launch order.
func (p CodexCachePaths) OverrideArgs() []string {
	goBuild, _ := json.Marshal(p.GoBuild)
	lint, _ := json.Marshal(p.Lint)
	temp, _ := json.Marshal(p.Temp)
	root, _ := json.Marshal(p.Runtime)
	return []string{
		"-c", "shell_environment_policy.set.GOCACHE=" + string(goBuild),
		"-c", "shell_environment_policy.set.GOLANGCI_LINT_CACHE=" + string(lint),
		"-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true",
		"-c", "shell_environment_policy.set.TMPDIR=" + string(temp), "-c", "shell_environment_policy.set.GOTMPDIR=" + string(temp), "-c", "shell_environment_policy.set.WEFT_RUNTIME_DIR=" + string(root),
	}
}

// WritableRoots preserves the Git fixture's independent grant calculation.
func (p CodexCachePaths) WritableRoots(git []string) []string {
	return append(git, p.GoBuild, p.Lint, p.Temp, filepath.Join(p.Runtime, "maintenance"))
}
