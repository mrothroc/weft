package codex

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestDefaultEngineLaunchResolvesExecutableOnPATH(t *testing.T) {
	binary := executortest.WriteEnvironmentProbe(t, "codex", "PATH", "CODEX_API_KEY")
	path := setCodexProbePath(t, binary)
	t.Setenv("CODEX_API_KEY", "fixture-codex")
	t.Setenv("WEFT_PATH_TEST_CANARY", "fixture-ambient")
	adapter, err := NewAdapterFactory(nil)(executor.ExecutorConfig{Name: "operator-alias", Adapter: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	runCodexEnvironmentProbe(t, adapter, testQuest())
	got := executortest.ReadProbeEnvironment(t, binary, "env")
	if got["PATH"] != path || got["CODEX_API_KEY"] != "fixture-codex" {
		t.Error("PATH-resolved Codex did not receive its runtime/provider defaults")
	}
	if _, ok := got["WEFT_PATH_TEST_CANARY"]; ok {
		t.Error("PATH-resolved engine inherited an ambient WEFT variable")
	}
}

func TestVersionProbeUsesRuntimeEnvironment(t *testing.T) {
	binary := executortest.WriteEnvironmentProbe(t, "codex", "PATH", "TERM")
	path := setCodexProbePath(t, binary)
	t.Setenv("TERM", "dumb")
	t.Setenv("CODEX_API_KEY", "fixture-codex")
	t.Setenv("OPENAI_API_KEY", "fixture-openai")
	t.Setenv("WEFT_TASK_TOKEN", "fixture-ambient")
	t.Setenv("FIXTURE_CUSTOM_PROVIDER_KEY", "fixture-other-provider")
	cfg := executor.ExecutorConfig{Name: "probe", Adapter: "codex"}
	cfg.EnvAllowlist = []string{"PATH", "CODEX_API_KEY", "FIXTURE_CUSTOM_PROVIDER_KEY"}
	adapter, err := NewAdapterFactory(nil)(cfg)
	if err != nil {
		t.Fatal(err)
	}
	quest := testQuest()
	quest.Credentials.TaskToken = "fixture-bound-codex-token"
	runCodexEnvironmentProbe(t, adapter, quest)
	got := executortest.ReadProbeEnvironment(t, binary, "version")
	if got["PATH"] != path || got["TERM"] != "dumb" {
		t.Error("Codex metadata probe lacks the approved runtime environment")
	}
	for _, key := range []string{"HOME", "CODEX_API_KEY", "OPENAI_API_KEY", "WEFT_TASK_TOKEN", "FIXTURE_CUSTOM_PROVIDER_KEY"} {
		if _, ok := got[key]; ok {
			t.Errorf("version probe received %s", key)
		}
	}
}

func TestNativeSessionEnvAllowlist(t *testing.T) {
	binary := executortest.WriteEnvironmentProbe(t, "codex", "FIXTURE_SESSION_PROFILE")
	setCodexProbePath(t, binary)
	t.Setenv("FIXTURE_SESSION_PROFILE", "fixture-profile")
	t.Setenv("CODEX_API_KEY", "fixture-default-provider")
	for name, factory := range map[string]executor.AdapterFactory{
		"inprocess": NewAdapterFactory(nil),
		"worker":    NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, nil),
	} {
		t.Run(name, func(t *testing.T) {
			for _, phase := range []string{"fresh", "resume"} {
				t.Run(phase, func(t *testing.T) {
					cfg := sessionConfig()
					t.Setenv("FIXTURE_SESSION_PROFILE", phase)
					cfg.EnvAllowlist = []string{"PATH", "FIXTURE_SESSION_PROFILE"}
					if phase == "resume" {
						cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{
							Engine: cfg.Name, SessionID: "native-a", AdapterVersion: nativeVersion,
							Principal: cfg.Invocation.Session.Principal, PortabilityScope: cfg.Invocation.Session.PortabilityScope,
						}
					}
					adapter, err := factory(cfg)
					if err != nil {
						t.Fatal(err)
					}
					runCodexEnvironmentProbe(t, adapter, testQuest())
					got := executortest.ReadProbeEnvironment(t, binary, "env")
					if got["FIXTURE_SESSION_PROFILE"] != phase {
						t.Error("native session did not use the recipe's opt-in")
					}
					if _, ok := got["CODEX_API_KEY"]; ok {
						t.Error("native session merged a provider default into the replacement")
					}
				})
			}
		})
	}
}

func setCodexProbePath(t *testing.T, binary string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	path := strings.Join([]string{filepath.Dir(binary), filepath.Dir(git)}, string(filepath.ListSeparator))
	t.Setenv("PATH", path)
	t.Setenv("HOME", t.TempDir())
	return path
}

func runCodexEnvironmentProbe(t *testing.T, adapter executor.Executor, quest *executor.Quest) {
	t.Helper()
	events, err := adapter.Execute(t.Context(), t.TempDir(), quest)
	if err != nil {
		t.Fatal(err)
	}
	complete := false
	for event := range events {
		switch event := event.(type) {
		case executor.FailedEvent:
			t.Errorf("Codex probe failed: %v", event.Err)
		case executor.CompleteEvent:
			complete = true
		}
	}
	if !complete {
		t.Fatal("Codex probe did not complete")
	}
}
