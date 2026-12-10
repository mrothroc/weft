package cliexec

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestEngineLaunchDefaultEnvironment(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".weft", "auth.json"), []byte(`{"token":"fixture-home-login"}`), 0600); err != nil {
		t.Fatal(err)
	}
	runtimeEnv := map[string]string{
		"PATH": probeGitPath(t), "TMPDIR": t.TempDir(), "HOME": home, "TERM": "xterm",
		"LANG": "C", "LC_ALL": "C", "LC_CTYPE": "C", "LC_COLLATE": "C", "LC_MESSAGES": "C",
		"LC_MONETARY": "C", "LC_NUMERIC": "C", "LC_TIME": "C", "LC_ADDRESS": "C",
		"LC_IDENTIFICATION": "C", "LC_MEASUREMENT": "C", "LC_NAME": "C", "LC_PAPER": "C",
		"LC_TELEPHONE": "C",
	}
	providers := map[string]string{
		"OPENAI_API_KEY": "fixture-openai", "CODEX_API_KEY": "",
		"ANTHROPIC_API_KEY": "fixture-anthropic", "ANTHROPIC_AUTH_TOKEN": "fixture-anthropic-token",
		"CLAUDE_CODE_OAUTH_TOKEN": "fixture-claude", "OPENCODE_API_KEY": "fixture-opencode",
		"GEMINI_API_KEY": "fixture-unrelated-provider",
	}
	for key, value := range runtimeEnv {
		t.Setenv(key, value)
	}
	for key, value := range providers {
		t.Setenv(key, value)
	}
	for _, key := range append(plugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL", "WEFT_NEW_CREDENTIAL",
		"LC_VENDOR_TEST", "UNRELATED_PROBE") {
		t.Setenv(key, "ambient-fixture")
	}
	t.Setenv("WEFT_PLUGIN_ENV_MODE", "observe")
	valueKeys := slices.Collect(maps.Keys(runtimeEnv))
	valueKeys = append(valueKeys, slices.Collect(maps.Keys(providers))...)
	binary := executortest.WriteEnvironmentProbe(t, "probe", valueKeys...)
	t.Setenv("GOCACHE", t.TempDir())
	injectedKeys := []string{"PWD", "GIT_TERMINAL_PROMPT", "GIT_ASKPASS", "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE", "GIT_CONFIG_COUNT"}
	for i := range len(baseLaunchGitConfig) {
		suffix := strconv.Itoa(i)
		injectedKeys = append(injectedKeys, "GIT_CONFIG_KEY_"+suffix, "GIT_CONFIG_VALUE_"+suffix)
	}
	for adapter, defaultKeys := range map[string][]string{
		"codex": {"OPENAI_API_KEY", "CODEX_API_KEY"}, "claude": {"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"},
		"opencode": {"OPENCODE_API_KEY"}, "pi": nil,
	} {
		t.Run(adapter, func(t *testing.T) {
			result := Run(t.Context(), Invocation{AdapterKind: adapter, Binary: binary, Dir: dir})
			if result.Class != execproc.Success || result.Err != nil {
				t.Fatalf("environment probe did not complete: %v %v", result.Class, result.Err)
			}
			got := executortest.ReadProbeEnvironment(t, binary, "env")
			want := maps.Clone(runtimeEnv)
			for _, key := range defaultKeys {
				want[key] = providers[key]
			}
			for key, value := range want {
				if actual, ok := got[key]; !ok || actual != value {
					t.Errorf("missing or changed child value for %s", key)
				}
			}
			for _, key := range injectedKeys {
				if _, ok := got[key]; !ok {
					t.Errorf("missing launch-owned key %s", key)
				}
			}
			for _, key := range slices.Sorted(maps.Keys(got)) {
				if _, allowed := want[key]; !allowed && !slices.Contains(injectedKeys, key) {
					t.Errorf("unexpected child name %s", key)
				}
			}
		})
	}
}

func TestEngineLaunchEmptyEnvironment(t *testing.T) {
	t.Setenv("PATH", probeGitPath(t))
	t.Setenv("ENGINE_PARENT_CANARY", "ambient")
	binary := executortest.WriteEnvironmentProbe(t, "probe")
	inv := Invocation{Binary: binary, Dir: t.TempDir()}
	inv.EnvAllowlist = []string{}
	result := Run(t.Context(), inv)
	if result.Class != execproc.Success || result.Err != nil {
		t.Fatalf("repo-free empty launch did not run: %v %v", result.Class, result.Err)
	}
	if got := executortest.ReadProbeEnvironment(t, binary, "env"); len(got) != 0 {
		t.Fatalf("explicit empty launch inherited names: %q", slices.Sorted(maps.Keys(got)))
	}
}

func TestHostGitPreflightUsesHostPath(t *testing.T) {
	t.Setenv("PATH", probeGitPath(t))
	t.Setenv("TERM", "fixture-term")
	binary := executortest.WriteEnvironmentProbe(t, "probe", "TERM")
	inv := Invocation{Binary: binary, Dir: t.TempDir(), EnvAllowlist: []string{"TERM"}}
	result := Run(t.Context(), inv)
	if result.Class != execproc.Success || result.Err != nil {
		t.Fatalf("host Git preflight could not use host PATH: %v %v", result.Class, result.Err)
	}
	got := executortest.ReadProbeEnvironment(t, binary, "env")
	if _, present := got["PATH"]; present || got["TERM"] != "fixture-term" {
		t.Errorf("engine did not receive its PATH-free profile: %v", got)
	}
}

func TestEmptyEngineEnvRefusesRequiredInjections(t *testing.T) {
	t.Setenv("PATH", probeGitPath(t))
	t.Setenv("HOME", t.TempDir())
	binary := executortest.WriteEnvironmentProbe(t, "probe")
	for _, reason := range []string{"git", "token", "cache"} {
		t.Run(reason, func(t *testing.T) {
			inv := Invocation{Binary: binary, Dir: t.TempDir()}
			inv.EnvAllowlist = []string{}
			switch reason {
			case "git":
				repositoryGit(t, inv.Dir, "init", "-q")
			case "token":
				inv.TaskToken = "fixture-empty-bound-token"
			case "cache":
				inv.RunPaths = RunEnvironmentPaths{GoCache: t.TempDir(), GolangCILintCache: t.TempDir()}
			}
			t.Cleanup(func() { _ = os.Remove(binary + ".env.json") })
			result := Run(t.Context(), inv)
			if result.Class != execproc.StartError || result.Err == nil ||
				!strings.Contains(strings.ToLower(result.Err.Error()), reason) ||
				!strings.Contains(result.Err.Error(), "env_allowlist") {
				t.Errorf("expected env_allowlist refusal naming %s, got %v %v", reason, result.Class, result.Err)
			}
			if _, err := os.Stat(binary + ".env.json"); !os.IsNotExist(err) {
				t.Errorf("engine turn started after incompatible empty profile: %v", err)
			}
		})
	}
}

func TestEngineLaunchTrustedInjections(t *testing.T) {
	t.Setenv("PATH", probeGitPath(t))
	for _, key := range plugin.CredentialEnvKeys() {
		t.Setenv(key, "ambient-credential-fixture")
	}
	t.Setenv("WEFT_WORKER_CREDENTIAL", "ambient-worker-fixture")
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	t.Setenv("PWD", t.TempDir())
	names := []string{"PATH", "GOCACHE", "GOLANGCI_LINT_CACHE", "GIT_TERMINAL_PROMPT", "PWD"}
	binary := executortest.WriteEnvironmentProbe(t, "probe", "GOCACHE", "GOLANGCI_LINT_CACHE",
		"WEFT_TASK_TOKEN", "GIT_TERMINAL_PROMPT", "GIT_ASKPASS", "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE", "PWD")
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("GOLANGCI_LINT_CACHE", t.TempDir())
	inv := Invocation{Binary: binary, Dir: t.TempDir(), TaskToken: "fixture-authorized-task-token"}
	inv.EnvAllowlist = names
	goCache, lintCache := t.TempDir(), t.TempDir()
	inv.RunPaths = RunEnvironmentPaths{GoCache: goCache, GolangCILintCache: lintCache}
	result := Run(t.Context(), inv)
	if result.Class != execproc.Success || result.Err != nil {
		t.Fatalf("launch with bound inputs did not run: %v %v", result.Class, result.Err)
	}
	got := executortest.ReadProbeEnvironment(t, binary, "env")
	for key, value := range map[string]string{
		"WEFT_TASK_TOKEN": inv.TaskToken, "GOCACHE": goCache, "GOLANGCI_LINT_CACHE": lintCache,
		"PWD": inv.Dir, "GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": "/usr/bin/false",
		"SSH_ASKPASS": "/usr/bin/false", "SSH_ASKPASS_REQUIRE": "never",
	} {
		if got[key] != value {
			t.Errorf("missing or overridden trusted engine input %s", key)
		}
	}
	for key := range got {
		if strings.HasPrefix(key, "WEFT_") && key != "WEFT_TASK_TOKEN" {
			t.Errorf("ambient weft name reached the engine: %s", key)
		}
	}
}

func TestEngineGitPreflightUsesProjectedEnvironment(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(realGit))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("OPENAI_API_KEY", "fixture-provider")
	t.Setenv("FIXTURE_CUSTOM_PROVIDER_KEY", "fixture-custom-provider")
	repo, xdg, shimDir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	repositoryGit(t, repo, "init", "-q")
	// Git can list global-only remotes but get-url requires a local remote.
	repositoryGit(t, repo, "remote", "add", "external", "file:///fixture-fetch")
	if err := os.Mkdir(filepath.Join(xdg, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	config := "[weft]\n\txdgWitness = admitted\n"
	if err := os.WriteFile(filepath.Join(xdg, "git", "config"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	binary := executortest.WriteEnvironmentProbe(t, "probe", "XDG_CONFIG_HOME", "WEFT_TASK_TOKEN", "FIXTURE_CUSTOM_PROVIDER_KEY")
	trace := filepath.Join(shimDir, "trace")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	executortest.WriteFakeExecutable(t, filepath.Join(shimDir, "git"), "#!/bin/sh\n"+
		"printf '%s %s %s %s\\n' \"$*\" \"${WEFT_TASK_TOKEN+task}${OPENAI_API_KEY+provider}${FIXTURE_CUSTOM_PROVIDER_KEY+custom}\" \"${XDG_CONFIG_HOME:+xdg}\" \"${HOME:+home}\" >> "+quote(trace)+"\n"+
		"if [ \"$*\" = remote ]; then [ \"$("+quote(realGit)+" config --get weft.xdgWitness)\" = admitted ] || exit 98; fi\n"+
		"exec "+quote(realGit)+" \"$@\"\n")
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+filepath.Dir(realGit))
	inv := Invocation{Binary: binary, Dir: repo, AdapterKind: "codex", TaskToken: "fixture-bound-probe-token"}
	inv.EnvAllowlist = []string{"PATH", "XDG_CONFIG_HOME", "GIT_CONFIG_NOSYSTEM", "OPENAI_API_KEY", "FIXTURE_CUSTOM_PROVIDER_KEY"}
	result := Run(t.Context(), inv)
	if result.Class != execproc.Success || result.Err != nil {
		calls, _ := os.ReadFile(trace)
		t.Fatalf("guarded launch did not complete: %v %v; Git fixture calls:\n%s", result.Class, result.Err, calls)
	}
	got := executortest.ReadProbeEnvironment(t, binary, "env")
	for key, value := range map[string]string{
		"XDG_CONFIG_HOME": xdg, "WEFT_TASK_TOKEN": inv.TaskToken, "FIXTURE_CUSTOM_PROVIDER_KEY": "fixture-custom-provider",
	} {
		if got[key] != value {
			t.Errorf("engine did not receive %s", key)
		}
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.HasSuffix(line, "  xdg home") {
			t.Errorf("Git did not receive just the required inputs: %q", line)
		}
	}
	if !strings.Contains(string(data), "remote get-url --push --all external  xdg home") {
		t.Error("Git did not verify the local remote with the XDG configuration admitted")
	}
}

func probeGitPath(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(git)
}
