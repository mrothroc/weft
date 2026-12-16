package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"

	"wefthq.dev/weft/core/execproc"
)

// MinimumVersion is the oldest Codex CLI release admitted by the adapter.
const MinimumVersion = "0.172.0"

type codexVersionVerdict struct {
	info       os.FileInfo
	version    string
	runtimeEnv []string
}

var codexVersions = struct {
	sync.Mutex
	byPath map[string]codexVersionVerdict
}{byPath: make(map[string]codexVersionVerdict)}

func checkCodexBinary(ctx context.Context, binary string, runtimeEnv []string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", codexVersionRefusal("unknown", "cannot locate the executable")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", codexVersionRefusal("unknown", "cannot resolve the executable path")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", codexVersionRefusal("unknown", "cannot identify the executable")
	}

	codexVersions.Lock()
	cached := codexVersions.byPath[path]
	codexVersions.Unlock()
	if cached.info != nil && sameCodexExecutable(cached.info, info) && slices.Equal(runtimeEnv, cached.runtimeEnv) {
		return admitCodexVersion(path, cached.version)
	}

	version, err := probeCodexVersion(ctx, path, runtimeEnv)
	if err != nil {
		return "", err
	}
	current, err := os.Stat(path)
	if err != nil || !sameCodexExecutable(info, current) {
		return "", codexVersionRefusal(version, "executable changed during the version probe")
	}
	codexVersions.Lock()
	codexVersions.byPath[path] = codexVersionVerdict{info: current, version: version, runtimeEnv: slices.Clone(runtimeEnv)}
	codexVersions.Unlock()
	return admitCodexVersion(path, version)
}

func sameCodexExecutable(first, second os.FileInfo) bool {
	return os.SameFile(first, second) && first.ModTime().Equal(second.ModTime()) && first.Size() == second.Size()
}

// versionProbeCeiling bounds the metadata probe; an earlier launch deadline in
// ctx still wins. It matches the launch Git verification ceiling. A launch
// deadline alone is not enough: it is the whole engine attempt, so a hung
// binary would hold the launch for that long. The previous 2s cut-off refused a
// healthy Codex whose first exec stalled for 2.3s on a loaded host.
const versionProbeCeiling = 5 * time.Second

func probeCodexVersion(ctx context.Context, path string, runtimeEnv []string) (string, error) {
	result := execproc.Run(execproc.WithoutValues(ctx), execproc.Spec{
		Binary: path, Args: []string{"--version"}, Env: runtimeEnv, ReplaceEnv: true,
		Timeout: versionProbeCeiling, WaitDelay: 100 * time.Millisecond, MaxCaptureBytes: 256,
	})
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", codexVersionRefusal("unknown", "version probe timed out")
		}
		return "", err
	}
	if result.Class == execproc.Timeout {
		return "", codexVersionRefusal("unknown", "version probe timed out")
	}
	if result.Class != execproc.Success || result.Err != nil {
		return "", codexVersionRefusal("unknown", "version probe failed")
	}
	version, ok := ParseVersion(result.Stdout)
	if !ok || result.StdoutTruncated {
		return "", codexVersionRefusal("unknown", "unrecognized version output")
	}
	return version, nil
}

// ParseVersion decodes the output of the CLI's read-only version command.
func ParseVersion(output string) (string, bool) {
	version, ok := strings.CutPrefix(strings.TrimSpace(output), "codex-cli ")
	release, _, _ := strings.Cut(version, "-")
	release, _, _ = strings.Cut(release, "+")
	if !ok || strings.Count(release, ".") != 2 || !semver.IsValid("v"+version) {
		return "", false
	}
	return version, true
}

// MeetsMinimumVersion compares a parsed version against the adapter floor.
func MeetsMinimumVersion(version string) bool {
	return semver.Compare("v"+version, "v"+MinimumVersion) >= 0
}

func admitCodexVersion(path, version string) (string, error) {
	if !MeetsMinimumVersion(version) {
		return "", codexVersionRefusal(version, "version is too old")
	}
	return path, nil
}

func codexVersionRefusal(found, reason string) error {
	return fmt.Errorf("codex engine requires at least %s (found %s: %s). Upgrade Codex on the execution host or set binary_path to a compatible executable", MinimumVersion, found, reason)
}
