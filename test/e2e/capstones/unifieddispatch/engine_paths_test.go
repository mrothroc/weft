//go:build darwin || linux

package unifieddispatch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func unavailableFixtureEngines() map[string]string {
	const refuse = "#!/bin/sh\necho 'unexpected fixture engine selection' >&2\nexit 79\n"
	return map[string]string{"pi": refuse, "claude": refuse, "opencode": refuse}
}

func fixtureEnvironmentValue(t *testing.T, env []string, key string) string {
	t.Helper()
	for _, entry := range env {
		if name, value, ok := strings.Cut(entry, "="); ok && name == key {
			return value
		}
	}
	t.Fatalf("fixture environment missing %s", key)
	return ""
}

func assertFixtureEnginePaths(t *testing.T, f *e2eutil.PublicationFixture, names ...string) {
	t.Helper()
	root, err := os.OpenRoot(f.Env.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, env := range [][]string{f.Env.MCP.Cmd.Env, f.ChildEnv} {
		for _, name := range names {
			cmd := exec.Command("/bin/sh", "-c", `command -v "$1"`, "fixture-engine", name)
			cmd.Env = env
			out, err := cmd.Output()
			want := filepath.Join(f.Env.Root, "bin", name)
			resolved, resolveErr := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
			expected, expectedErr := filepath.EvalSymlinks(want)
			info, statErr := root.Lstat(filepath.Join("bin", name))
			if err != nil || resolveErr != nil || expectedErr != nil || statErr != nil || !info.Mode().IsRegular() || resolved != expected {
				t.Fatalf("fixture engine %s resolves to %q, want %q: %v (PATH=%s)", name, out, want, err, fixtureEnvironmentValue(t, env, "PATH"))
			}
		}
	}
}
