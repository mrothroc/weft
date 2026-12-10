package claude

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// Recorded on this host with Claude Code 2.1.337 (2026-12-06):
//
//	`claude auth status` logged in:  exit 0, JSON "loggedIn": true,
//	  "authMethod": "claude.ai".
//	`claude auth status` logged out: exit 1, JSON "loggedIn": false,
//	  "authMethod": "none", "apiProvider": "firstParty".
const (
	claudeReadyScript = `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s' '{"loggedIn":true,"authMethod":"claude.ai"}'
  exit 0
fi
exit 9
`
	claudeUnavailableScript = `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s' '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'
  exit 1
fi
exit 9
`
)

// claudeReadinessProbe builds a Claude executor over a fake CLI and returns its
// readiness capability.
func claudeReadinessProbe(t *testing.T, script string) executor.ReadinessProbe {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "claude")
	executortest.WriteFakeEngine(t, binary, script)
	probe, ok := any(NewClaudeCodeExecutor(Config{BinaryPath: binary})).(executor.ReadinessProbe)
	if !ok {
		t.Fatal("claude executor does not implement executor.ReadinessProbe")
	}
	return probe
}

// AC1: only exit 0 with loggedIn true is Ready; only exit 1 with a parseable
// loggedIn false is Unavailable; every contradiction or unparseable output is
// Unknown so dispatch proceeds.
func TestClaudeReadinessProbeMapsAuthStatus(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   executor.Readiness
	}{
		{"logged in exit 0", claudeReadyScript, executor.ReadinessReady},
		{"logged out exit 1", claudeUnavailableScript, executor.ReadinessUnavailable},
		{"unparseable exit 0", `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf 'not json'
  exit 0
fi
exit 9
`, executor.ReadinessUnknown},
		{"exit 0 with logged in false", `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s' '{"loggedIn":false}'
  exit 0
fi
exit 9
`, executor.ReadinessUnknown},
		{"exit 1 with logged in true", `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s' '{"loggedIn":true}'
  exit 1
fi
exit 9
`, executor.ReadinessUnknown},
		{"other exit", `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s' '{"loggedIn":false}'
  exit 2
fi
exit 9
`, executor.ReadinessUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, err := claudeReadinessProbe(t, tc.script).ProbeReadiness(t.Context())
			if err != nil {
				t.Fatalf("ProbeReadiness: %v", err)
			}
			if state != tc.want {
				t.Fatalf("Readiness = %v, want %v", state, tc.want)
			}
		})
	}
}

// AC2: the probe argv is exactly `auth status`, with no exec, run or prompt
// argument.
func TestClaudeReadinessProbeArgvOwner(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "claude")
	argvFile := binary + ".argv"
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s\n' "$@" > "$0.argv"
  printf '%s' '{"loggedIn":true,"authMethod":"claude.ai"}'
  exit 0
fi
exit 9
`)
	probe, ok := any(NewClaudeCodeExecutor(Config{BinaryPath: binary})).(executor.ReadinessProbe)
	if !ok {
		t.Fatal("claude executor does not implement executor.ReadinessProbe")
	}
	if _, err := probe.ProbeReadiness(t.Context()); err != nil {
		t.Fatalf("ProbeReadiness: %v", err)
	}
	raw, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("read probe argv: %v", err)
	}
	got := strings.Fields(string(raw))
	if want := []string{"auth", "status"}; !slices.Equal(got, want) {
		t.Fatalf("probe argv = %q, want %q (no exec, run or prompt argument)", got, want)
	}
}

// AC3: a fake that sleeps past the preflight bound yields Unknown, and the
// probe returns well before its own 5s DefaultReadinessProbeTimeout because the
// caller's shorter deadline wins.
func TestClaudeReadinessProbeHonoursBound(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "claude")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  sleep 30
fi
exit 0
`)
	probe, ok := any(NewClaudeCodeExecutor(Config{BinaryPath: binary})).(executor.ReadinessProbe)
	if !ok {
		t.Fatal("claude executor does not implement executor.ReadinessProbe")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	state, err := probe.ProbeReadiness(ctx)
	if err != nil {
		t.Fatalf("ProbeReadiness: %v", err)
	}
	if state != executor.ReadinessUnknown {
		t.Fatalf("state past the bound = %v, want Unknown", state)
	}
	if elapsed := time.Since(started); elapsed >= executor.DefaultReadinessProbeTimeout/2 {
		t.Fatalf("probe took %v, want well under the %v default bound", elapsed, executor.DefaultReadinessProbeTimeout)
	}
}

func TestClaudeReadinessProbeUsesLaunchEnvironment(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "claude")
	envFile := binary + ".env"
	t.Setenv("GH_TOKEN", "forge-secret")
	t.Setenv("GIT_DIR", "/should/not/reach/the/child")
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_API_KEY", "provider-fixture")
	t.Setenv("WEFT_TASK_TOKEN", "ambient-task-token")
	t.Setenv("WEFT_API_TOKEN", "ambient-weft-token")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  env > "$0.env"
  printf '%s' '{"loggedIn":true,"authMethod":"claude.ai"}'
  exit 0
fi
exit 9
`)
	for _, profile := range []struct {
		name       string
		names      []string
		wantConfig string
	}{
		{name: "default"},
		{name: "opt-in", names: []string{"PATH", "ANTHROPIC_API_KEY", "CLAUDE_CONFIG_DIR"}, wantConfig: configDir},
	} {
		t.Run(profile.name, func(t *testing.T) {
			probe := NewClaudeCodeExecutor(Config{BinaryPath: binary, EnvAllowlist: profile.names})
			state, err := probe.ProbeReadiness(t.Context())
			if err != nil || state != executor.ReadinessReady {
				t.Fatalf("readiness = %v, %v; want Ready", state, err)
			}
			child := readProbeEnv(t, envFile)
			for _, key := range []string{"GH_TOKEN", "GIT_DIR", "WEFT_TASK_TOKEN", "WEFT_API_TOKEN"} {
				if _, present := child[key]; present {
					t.Errorf("readiness probe received %s", key)
				}
			}
			if got, present := child["CLAUDE_CONFIG_DIR"]; present != (profile.wantConfig != "") || got != profile.wantConfig {
				t.Errorf("CLAUDE_CONFIG_DIR = %q (present %t), want %q", got, present, profile.wantConfig)
			}
			if child["ANTHROPIC_API_KEY"] != "provider-fixture" || child["HOME"] != os.Getenv("HOME") {
				t.Error("readiness probe did not receive native HOME and its provider key")
			}
		})
	}
}

// readProbeEnv parses KEY=VALUE lines the fake engine wrote from `env`.
func readProbeEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read probe environment: %v", err)
	}
	env := make(map[string]string)
	for _, entry := range strings.Split(string(raw), "\n") {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			env[name] = value
		}
	}
	return env
}
