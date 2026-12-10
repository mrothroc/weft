package stdio

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestStdioLaunchEnvAllowlist(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(git))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENAI_API_KEY", "fixture-provider")
	t.Setenv("FIXTURE_STDIO_PROVIDER_KEY", "fixture-stdio")
	for _, key := range plugin.CredentialEnvKeys() {
		t.Setenv(key, "fixture-ambient-authority")
	}
	t.Setenv("WEFT_STDIO_CANARY", "fixture-ambient")
	binary := executortest.WriteEnvironmentProbe(t, "stdio", "PATH", "HOME", "FIXTURE_STDIO_PROVIDER_KEY", "WEFT_TASK_TOKEN")
	for _, mode := range []string{"default", "explicit"} {
		t.Run(mode, func(t *testing.T) {
			cfg := executor.ExecutorConfig{BinaryPath: binary}
			quest := &executor.Quest{Task: executor.TaskIdentity{ID: "stdio-probe"}}
			if mode == "explicit" {
				cfg.EnvAllowlist = []string{"PATH", "FIXTURE_STDIO_PROVIDER_KEY"}
				quest.Credentials.TaskToken = "fixture-stdio-bound-token"
			}
			runStdioEnvironmentProbe(t, cfg, quest)
			got := executortest.ReadProbeEnvironment(t, binary, "env")
			if got["HOME"] != home || got["PATH"] != filepath.Dir(git) {
				t.Error("stdio probe lacks its runtime and native home")
			}
			if _, ok := got["OPENAI_API_KEY"]; ok {
				t.Error("stdio inherited an unrelated provider default")
			}
			for key := range got {
				if strings.HasPrefix(key, "WEFT_") && (key != "WEFT_TASK_TOKEN" || mode == "default") {
					t.Errorf("stdio inherited %s", key)
				}
			}
			if mode == "explicit" {
				if got["FIXTURE_STDIO_PROVIDER_KEY"] != "fixture-stdio" || got["WEFT_TASK_TOKEN"] != quest.Credentials.TaskToken {
					t.Error("stdio did not receive its exact opt-in and bound token")
				}
				stdin, err := os.ReadFile(binary + ".stdin")
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(stdin, []byte(quest.Credentials.TaskToken)) {
					t.Error("stdio protocol serialized the task token")
				}
			} else if _, ok := got["FIXTURE_STDIO_PROVIDER_KEY"]; ok {
				t.Error("stdio inherited a provider key without opt-in")
			}
		})
	}
}

func TestStdioLaunchEmptyEnvironment(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(git))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STDIO_PARENT_CANARY", "fixture-ambient")
	binary := executortest.WriteEnvironmentProbe(t, "stdio")
	cfg := executor.ExecutorConfig{BinaryPath: binary}
	cfg.EnvAllowlist = []string{}
	runStdioEnvironmentProbe(t, cfg, &executor.Quest{Task: executor.TaskIdentity{ID: "empty-stdio"}})
	if got := executortest.ReadProbeEnvironment(t, binary, "env"); len(got) != 0 {
		t.Fatalf("explicit empty stdio launch inherited names: %q", slices.Sorted(maps.Keys(got)))
	}
}

func runStdioEnvironmentProbe(t *testing.T, cfg executor.ExecutorConfig, quest *executor.Quest) {
	t.Helper()
	adapter, err := NewFactory()(cfg)
	if err != nil {
		t.Fatal(err)
	}
	events, err := adapter.Execute(t.Context(), t.TempDir(), quest)
	if err != nil {
		t.Fatal(err)
	}
	var complete bool
	for event := range events {
		switch event := event.(type) {
		case executor.FailedEvent:
			t.Errorf("stdio probe failed: %v", event.Err)
		case executor.CompleteEvent:
			complete = event.TaskID == quest.Task.ID
		}
	}
	if !complete {
		t.Fatal("native probe did not complete over the stdio protocol")
	}
}
