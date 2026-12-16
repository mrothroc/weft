package codex

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
)

func writeVersionProbeFixture(t *testing.T, versionCommand string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeExecutable(t, binary, `#!/bin/sh
if [ "$1" = --version ]; then
  `+versionCommand+`
  exit
fi
exit 9
`)
	return binary
}

func TestVersionProbeUsesLaunchBudget(t *testing.T) {
	binary := writeVersionProbeFixture(t, "sleep 2.3\necho 'codex-cli 0.172.0'")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	path, err := checkCodexBinary(ctx, binary, nil)
	if err != nil {
		t.Fatalf("2.3s version probe refused within the launch budget: %v", err)
	}
	if path == "" {
		t.Fatal("admitted a codex binary without returning its path")
	}
}

func TestVersionProbeHungRespectsLaunchBudget(t *testing.T) {
	binary := writeVersionProbeFixture(t, "sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := checkCodexBinary(ctx, binary, nil)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("hung version probe was admitted")
	}
	if !strings.Contains(err.Error(), "version probe timed out") {
		t.Fatalf("hung version probe lacked a clear timeout reason: %v", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("hung version probe exceeded its 600ms launch budget: %s", elapsed)
	}
}

// A launch deadline covers the whole engine attempt, so a hung binary must be
// refused at the ceiling whether the deadline is distant or absent.
func TestVersionProbeHungRefusedAtCeiling(t *testing.T) {
	for _, tc := range []struct {
		name   string
		launch time.Duration
	}{
		{name: "no launch deadline"},
		{name: "distant launch deadline", launch: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary := writeVersionProbeFixture(t, "sleep 12\necho 'codex-cli 0.172.0'")
			ctx := t.Context()
			if tc.launch > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.launch)
				defer cancel()
			}
			started := time.Now()
			_, err := checkCodexBinary(ctx, binary, nil)
			elapsed := time.Since(started)
			if err == nil || !strings.Contains(err.Error(), "version probe timed out") {
				t.Fatalf("hung version probe: %v, want a version probe timeout", err)
			}
			if elapsed >= versionProbeCeiling+3*time.Second {
				t.Fatalf("hung version probe ran for %s, want at most the %s ceiling", elapsed, versionProbeCeiling)
			}
		})
	}
}
