//go:build darwin || linux

package fleetssh

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/shlex"

	"wefthq.dev/weft/internal/executor/executortest"
)

func TestLaunchAdmissionProbes(t *testing.T) {
	for _, tc := range []struct {
		name, targetOS, failingProbe string
		wantCalls                    int
	}{
		{"macos-pass", "darwin", "", 3},
		{"linux-pass", "linux", "", 3},
		{"engine-failure", "darwin", "engine", 1},
		{"git-version-failure", "darwin", "git-version", 2},
		{"git-endpoint-failure", "darwin", "git-remote", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := probeConfig(t)
			cfg.OS = tc.targetOS
			cfg.Budget = 0 // The approved default is a single 30-second budget.
			var calls []Probe
			var deadline time.Time
			start := time.Now()
			cfg.RunProbe = func(ctx context.Context, probe Probe) error {
				calls = append(calls, probe)
				got, ok := ctx.Deadline()
				if len(calls) == 1 {
					deadline = got
					if !ok || got.Before(start.Add(29*time.Second)) || got.After(time.Now().Add(30*time.Second)) {
						t.Errorf("default launch admission deadline = %v, want now + 30s", got)
					}
				} else if !ok || !got.Equal(deadline) {
					t.Error("probes did not share the same launch admission deadline")
				}
				return runFakeProbe(ctx, probe, "FAIL_PROBE="+tc.failingProbe)
			}
			err := RunPreflight(t.Context(), cfg)
			if tc.failingProbe != "" {
				requirePhase(t, err, "FLEET_PREFLIGHT_FAILED")
			} else if err != nil {
				t.Fatalf("%s launch admission failed: %v", cfg.OS, err)
			}
			want := []Probe{
				{Executable: cfg.Engines[0], Args: []string{"--version"}},
				{Executable: cfg.Git, Args: []string{"--version"}},
				{Executable: cfg.Git, Args: []string{"ls-remote", cfg.GitEndpoint}},
			}
			if len(calls) != tc.wantCalls {
				t.Fatalf("probe calls = %d, want %d", len(calls), tc.wantCalls)
			}
			for i, got := range calls {
				if got.Executable != want[i].Executable || !reflect.DeepEqual(got.Args, want[i].Args) {
					t.Fatalf("probe %d did not use the configured executable and read-only arguments", i+1)
				}
			}
			if len(calls) == 3 {
				assertPinnedGitProbe(t, calls[2], cfg.GitSSH)
			}
			assertNoEcho(t, "", err)
		})
	}
}

func TestLaunchAdmissionTimeout(t *testing.T) {
	cfg := probeConfig(t)
	cfg.Budget = 750 * time.Millisecond
	marker := filepath.Join(t.TempDir(), "fake-git-entered")
	var calls int
	var observedTimeout bool
	cfg.RunProbe = func(ctx context.Context, probe Probe) error {
		calls++
		if calls != 3 {
			return runFakeProbe(ctx, probe)
		}
		// An independent ceiling releases the fake even if launch admission
		// loses its timeout. Check the supplied context, not the ceiling.
		watchdog, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		err := runFakeProbe(watchdog, probe, "PROBE_ENTERED="+marker)
		observedTimeout = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return err
	}
	err := RunPreflight(t.Context(), cfg)
	requirePhase(t, err, "FLEET_PREFLIGHT_TIMEOUT")
	contents, readErr := os.ReadFile(marker)
	if readErr != nil || string(contents) != "entered" || calls != 3 || !observedTimeout {
		t.Fatalf("expected the third fake probe to enter and hit the launch admission deadline, calls=%d timeout=%v marker=%v", calls, observedTimeout, readErr)
	}
	assertNoEcho(t, "", err)
}

func requirePhase(t *testing.T, err error, code string) {
	t.Helper()
	requireCode(t, err, code)
	var admission *LaunchAdmissionError
	if !errors.As(err, &admission) || admission.Phase != "launch_admission" {
		t.Fatalf("refusal phase = %v, want launch_admission", err)
	}
}

func probeConfig(t *testing.T) PreflightConfig {
	t.Helper()
	dir := t.TempDir()
	engine, git := filepath.Join(dir, "fake-engine"), filepath.Join(dir, "fake-git")
	executortest.WriteFakeExecutable(t, engine, `#!/bin/sh
if [ "$#" -ne 1 ] || [ "$1" != --version ]; then exit 91; fi
if [ "${FAIL_PROBE:-}" = engine ]; then echo rejected-fixture-secret-0791 >&2; exit 17; fi
echo "fake engine 1"
`)
	executortest.WriteFakeExecutable(t, git, `#!/bin/sh
case "$#:$1" in
	1:--version) phase=git-version ;;
	2:ls-remote) phase=git-remote; [ "$2" = ssh://git@coordinator.invalid/repo.git ] || exit 92 ;;
	*) exit 93 ;;
esac
if [ "${FAIL_PROBE:-}" = "$phase" ]; then echo rejected-fixture-secret-0791 >&2; exit 17; fi
if [ "$phase" = git-remote ] && [ -n "${PROBE_ENTERED:-}" ]; then
	printf entered > "$PROBE_ENTERED"
	exec /bin/sleep 20
fi
`)
	pin, config, identity := filepath.Join(dir, "git-known-hosts"), filepath.Join(dir, "git-ssh-config"), filepath.Join(dir, "git-key")
	if err := os.WriteFile(pin, []byte("coordinator.invalid "+fixturePublicKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{config, identity} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return PreflightConfig{
		OS: "darwin", Engines: []string{engine}, Git: git,
		GitEndpoint: "ssh://git@coordinator.invalid/repo.git",
		GitSSH:      SSHConfig{Executable: "/usr/bin/ssh", Host: "coordinator.invalid", User: "git", Port: 22, KnownHostsFile: pin, ConfigFile: config, IdentityFile: identity},
	}
}

func runFakeProbe(ctx context.Context, probe Probe, extraEnv ...string) error {
	cmd := exec.CommandContext(ctx, probe.Executable, probe.Args...)
	cmd.Env = append(append(os.Environ(), probe.Env...), extraEnv...)
	output, err := cmd.CombinedOutput()
	if err != nil && len(output) != 0 {
		return errors.New(string(output))
	}
	return err
}

func assertPinnedGitProbe(t *testing.T, probe Probe, ssh SSHConfig) {
	t.Helper()
	var command string
	for _, env := range probe.Env {
		if value, ok := strings.CutPrefix(env, "GIT_SSH_COMMAND="); ok {
			command = value
		}
	}
	args, err := shlex.Split(command)
	if err != nil || len(args) == 0 || args[0] != ssh.Executable {
		t.Fatalf("git ls-remote did not select the configured SSH command, parse: %v", err)
	}
	want := map[string]bool{"StrictHostKeyChecking=yes": false, "UserKnownHostsFile=" + ssh.KnownHostsFile: false}
	for i, arg := range args[1:] {
		if _, ok := want[arg]; ok && i > 0 && args[i] == "-o" {
			want[arg] = true
		}
	}
	for arg, found := range want {
		if !found {
			t.Errorf("git ls-remote omitted pinned SSH option %q", arg)
		}
	}
}
