// Package gotestenv supplies environments for test-owned Go subprocesses.
package gotestenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// NoTelemetry preserves HOME and Go cache settings while preventing detached
// telemetry. ownedHome must be a test-owned HOME matching env; empty means an
// ambient query before HOME isolation, whose user configuration must not change.
func NoTelemetry(t testing.TB, env []string, ownedHome string, supplied ...GoCommandFactory) []string {
	t.Helper()
	return noTelemetryForOS(t, env, ownedHome, runtime.GOOS, supplied...)
}

func noTelemetryForOS(t testing.TB, env []string, ownedHome, goos string, supplied ...GoCommandFactory) []string {
	t.Helper()
	result := make([]string, 0, len(env)+2)
	home := ""
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if environmentNameEqual(key, "HOME", goos) {
			home = value
		}
		if environmentNameEqual(key, "GO_TELEMETRY_CHILD", goos) {
			continue
		}
		if ownedHome != "" && (environmentNameEqual(key, "XDG_CONFIG_HOME", goos) || environmentNameEqual(key, "APPDATA", goos) || environmentNameEqual(key, "TEST_TELEMETRY_DIR", goos)) {
			continue
		}
		result = append(result, entry)
	}
	if ownedHome == "" {
		// Ambient cache queries cannot run `go telemetry off` without changing the
		// operator's mode, or replace HOME without changing implicit cache paths.
		// Go 1.24.4 src/cmd/vendor/golang.org/x/telemetry/start.go:88-97 treats 2
		// as no further forking. Keep this internal fallback confined to one helper.
		return append(result, "GO_TELEMETRY_CHILD=2")
	}
	if home != ownedHome {
		t.Fatalf("telemetry fixture HOME %q does not match owned HOME %q", home, ownedHome)
	}
	if err := os.MkdirAll(ownedHome, 0700); err != nil {
		t.Fatal(err)
	}
	// Keep configuration test-owned on Linux/Windows too; these do not redirect
	// GOCACHE/GOMODCACHE/GOPATH. macOS derives UserConfigDir from HOME directly.
	result = append(result, "XDG_CONFIG_HOME="+filepath.Join(ownedHome, ".config"), "APPDATA="+filepath.Join(ownedHome, "AppData", "Roaming"))
	// Documented route: Go 1.24.4 src/cmd/go/internal/telemetrycmd/telemetry.go:42.
	// cmd/go/main.go:102-110 skips counter/parent startup for this command itself.
	// cmd/vendor/golang.org/x/telemetry/start.go:150-155 returns before counter.Open
	// or startChild when mode is off, so no writer outlives subsequent Go commands.
	cmd := telemetryCommand(t, supplied, "telemetry", "off")
	cmd.Dir, cmd.Env = ownedHome, result
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("disable fixture Go telemetry: %v\n%s", err, out)
	}
	return result
}

// GoCommandFactory constructs a command using an explicitly selected toolchain.
type GoCommandFactory func(...string) *exec.Cmd

func telemetryCommand(t testing.TB, supplied []GoCommandFactory, args ...string) *exec.Cmd {
	t.Helper()
	if len(supplied) == 0 {
		return exec.Command("go", args...)
	}
	if len(supplied) != 1 || supplied[0] == nil {
		t.Fatal("telemetry requires one non-nil Go command factory")
	}
	cmd := supplied[0](args...)
	if cmd == nil || cmd.Err != nil || !filepath.IsAbs(cmd.Path) {
		t.Fatalf("invalid explicit telemetry command: %v", cmd)
	}
	return cmd
}

func environmentNameEqual(a, b, goos string) bool {
	return a == b || goos == "windows" && strings.EqualFold(a, b)
}
