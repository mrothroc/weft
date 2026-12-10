package codex

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// Recorded on this host with codex-cli 0.173.0 (2026-12-06):
//
//	`codex login status` logged in:  exit 0, stdout "Logged in using ChatGPT".
//	`codex login status` logged out: exit 1, "Not logged in".
const (
	codexReadyScript = `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  echo 'Logged in using ChatGPT'
  exit 0
fi
exit 9
`
	codexUnavailableScript = `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  echo 'Not logged in'
  exit 1
fi
exit 9
`
	codexUnknownScript = `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  echo 'unexpected status'
  exit 2
fi
exit 9
`
)

// codexReadinessProbe builds a Codex executor over a fake CLI and returns its
// readiness capability. The assertion is the reachability check: a probe that
// exists but is not carried by the adapter Get returns is useless.
func codexReadinessProbe(t *testing.T, script string) executor.ReadinessProbe {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeEngine(t, binary, script)
	probe, ok := any(NewCodexExecutor(CodexConfig{BinaryPath: binary})).(executor.ReadinessProbe)
	if !ok {
		t.Fatal("codex executor does not implement executor.ReadinessProbe")
	}
	return probe
}

// AC1: the recorded login-status outputs map to Ready, Unavailable and Unknown.
func TestCodexReadinessProbeMapsLoginStatus(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   executor.Readiness
	}{
		{"logged in exit 0", codexReadyScript, executor.ReadinessReady},
		{"logged out exit 1", codexUnavailableScript, executor.ReadinessUnavailable},
		{"other exit", codexUnknownScript, executor.ReadinessUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, err := codexReadinessProbe(t, tc.script).ProbeReadiness(t.Context())
			if err != nil {
				t.Fatalf("ProbeReadiness: %v", err)
			}
			if state != tc.want {
				t.Fatalf("Readiness = %v, want %v", state, tc.want)
			}
		})
	}
}

// AC2: the probe argv is exactly `login status`, with no exec, run or prompt
// argument. The fake records what it actually received, so moving or extending
// the argv fails here.
func TestCodexReadinessProbeArgvOwner(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "codex")
	argvFile := binary + ".argv"
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  printf '%s\n' "$@" > "$0.argv"
  echo 'Logged in using ChatGPT'
  exit 0
fi
exit 9
`)
	probe, ok := any(NewCodexExecutor(CodexConfig{BinaryPath: binary})).(executor.ReadinessProbe)
	if !ok {
		t.Fatal("codex executor does not implement executor.ReadinessProbe")
	}
	if _, err := probe.ProbeReadiness(t.Context()); err != nil {
		t.Fatalf("ProbeReadiness: %v", err)
	}
	raw, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("read probe argv: %v", err)
	}
	got := strings.Fields(string(raw))
	if want := []string{"login", "status"}; !slices.Equal(got, want) {
		t.Fatalf("probe argv = %q, want %q (no exec, run or prompt argument)", got, want)
	}
}

// The ad hoc engine factory also builds the codex native-session shape
// (sessionExecutor) through CreateForExecution. Get returns the loaded shape,
// but both must carry the probe so whichever the host builds is probed.
func TestCodexSessionExecutorCarriesReadinessProbe(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeEngine(t, binary, codexUnavailableScript)
	instance, err := newSessionExecutor(executor.ExecutorConfig{Name: "codex", Adapter: "codex", Invocation: &executor.InvocationSettings{}}, binary, false, coreexecutor.VerbosityDefault)
	if err != nil {
		t.Fatalf("newSessionExecutor: %v", err)
	}
	probe, ok := instance.(executor.ReadinessProbe)
	if !ok {
		t.Fatalf("sessionExecutor %T does not implement executor.ReadinessProbe", instance)
	}
	state, err := probe.ProbeReadiness(t.Context())
	if err != nil {
		t.Fatalf("ProbeReadiness: %v", err)
	}
	if state != executor.ReadinessUnavailable {
		t.Fatalf("logged-out sessionExecutor readiness = %v, want Unavailable", state)
	}
}

// AC3: a fake that sleeps past the preflight bound yields Unknown, and the
// probe returns well before its own 5s DefaultReadinessProbeTimeout because the
// caller's shorter deadline wins.
func TestCodexReadinessProbeHonoursBound(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  sleep 30
fi
exit 0
`)
	probe, ok := any(NewCodexExecutor(CodexConfig{BinaryPath: binary})).(executor.ReadinessProbe)
	if !ok {
		t.Fatal("codex executor does not implement executor.ReadinessProbe")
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

func TestCodexReadinessProbeUsesLaunchEnvironment(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "codex")
	envFile := binary + ".env"
	t.Setenv("GH_TOKEN", "forge-secret")
	t.Setenv("GIT_DIR", "/should/not/reach/the/child")
	configDir := t.TempDir()
	t.Setenv("CODEX_HOME", configDir)
	t.Setenv("OPENAI_API_KEY", "provider-fixture")
	t.Setenv("WEFT_TASK_TOKEN", "ambient-task-token")
	t.Setenv("WEFT_API_TOKEN", "ambient-weft-token")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  env > "$0.env"
  echo 'Logged in using ChatGPT'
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
		{name: "opt-in", names: []string{"PATH", "OPENAI_API_KEY", "CODEX_HOME"}, wantConfig: configDir},
	} {
		t.Run(profile.name, func(t *testing.T) {
			probe := NewCodexExecutor(CodexConfig{BinaryPath: binary, EnvAllowlist: profile.names})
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
			if got, present := child["CODEX_HOME"]; present != (profile.wantConfig != "") || got != profile.wantConfig {
				t.Errorf("CODEX_HOME = %q (present %t), want %q", got, present, profile.wantConfig)
			}
			if child["OPENAI_API_KEY"] != "provider-fixture" || child["HOME"] != os.Getenv("HOME") {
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
