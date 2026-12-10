//go:build darwin || linux

package singleshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runContainmentProbe(t *testing.T, reporter *recordedAssertions, probe string) {
	t.Helper()
	switch probe {
	case "wire_traversal":
		temp := filepath.Clean(os.TempDir())
		rel, err := filepath.Rel(temp, "/synthetic-operator-home/.weft/cache")
		if err != nil {
			t.Fatal(err)
		}
		bad := temp + string(os.PathSeparator) + rel // Deliberately do not clean this witness.
		(&singleShotFixture{}).assertRunPathsUnderTestTree(reporter, fmt.Sprintf("workspace=%q", bad))
	case "object_json":
		binary := filepath.Join(t.TempDir(), "malformed-cli")
		singleShotWrite(t, binary, "#!/bin/sh\nprintf 'RV_CAP2_RAW_INVALID_JSON\\n'\n", 0700)
		(&singleShotFixture{binary: binary, root: t.TempDir(), env: os.Environ()}).object(reporter, "fixture")
	}
}

func testSingleShotContainmentReview(t *testing.T) {
	// The invoking operator's home is unreachable here: TestRunnerIsolatesTestProcessHome
	// guards RunTests' runtimeenv isolation.
	for _, tc := range []struct{ name, diagnostic string }{
		{"wire_traversal", "escapes the test temp tree"},
		{"object_json", "RV_CAP2_RAW_INVALID_JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectAssertionRejected(t, tc.diagnostic, func(reporter *recordedAssertions) {
				runContainmentProbe(t, reporter, tc.name)
			})
		})
	}
	t.Run("template_git_env", func(t *testing.T) {
		t.Setenv("GIT_TERMINAL_PROMPT", "1")
		t.Setenv("GIT_CONFIG_GLOBAL", "ambient")
		cmd := templateGitCommand(t.Context(), t.TempDir(), "status")
		seen := map[string]int{}
		for _, entry := range cmd.Env {
			key, value, _ := strings.Cut(entry, "=")
			seen[key]++
			if key == "GIT_TERMINAL_PROMPT" && value != "0" {
				t.Errorf("interactive prompt environment accepted: %s", entry)
			}
		}
		for _, key := range []string{"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_COUNT", "GIT_TERMINAL_PROMPT"} {
			if seen[key] != 1 {
				t.Errorf("duplicate/missing %s: %d entries", key, seen[key])
			}
		}
	})
	t.Run("template_git_cancelled_context", func(t *testing.T) {
		bin := t.TempDir()
		singleShotWrite(t, filepath.Join(bin, "git"), "#!/bin/sh\nexit 0\n", 0700)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := templateGitCommand(ctx, t.TempDir(), "status").Run()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context accepted: err=%v want context.Canceled", err)
		}
	})
}
