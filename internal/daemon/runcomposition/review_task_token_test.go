package runcomposition

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
)

// reviewTokenRegistry builds a registry with one "review-pi" executor whose
// adapter spawns the script at scriptPath.
func reviewTokenRegistry(t *testing.T, scriptPath string) *iexecutor.ExecutorRegistry {
	t.Helper()
	reg := iexecutor.NewExecutorRegistry()
	reg.RegisterAdapter("review-pi", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return pi.NewExecutor(pi.Config{BinaryPath: cfg.BinaryPath, Timeout: executortest.Timeout()}), nil
	})
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "review-pi", Adapter: "review-pi", BinaryPath: scriptPath}}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	return reg
}

func reviewMinimalSpec(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(iexecutor.Quest{Task: iexecutor.TaskIdentity{ID: "t", Title: "review token fixture"}})
	if err != nil {
		t.Fatalf("marshal quest: %v", err)
	}
	return raw
}

// Pi aliases receive the bound task capability, never an ambient capability.
func TestReviewEngineFactoryForwardsBoundPiTaskToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_TASK_TOKEN", "ambient-marker")
	spec := reviewMinimalSpec(t)

	cases := []struct {
		name  string
		token string
		want  string
	}{
		{name: "pool lease with token", token: "pool-token-123", want: "pool-token-123"},
		{name: "ad hoc lease without token", token: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			envFile := filepath.Join(dir, "env.txt")
			script := filepath.Join(dir, "mock-pi")
			content := `#!/bin/sh
printf '%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
cat > /dev/null
` + executortest.PiStreamScript(executortest.PiSuccess("ok"))
			if err := os.WriteFile(script, []byte(content), 0755); err != nil {
				t.Fatalf("write mock script: %v", err)
			}

			engine, err := EngineFactoryFromRegistry(reviewTokenRegistry(t, script))("review-pi")
			if err != nil {
				t.Fatalf("factory: %v", err)
			}
			lease := executor.TaskLease{TaskID: "t", TaskSpec: spec, TaskToken: tc.token}
			if _, err := engine.Execute(context.Background(), lease, &executor.Workspace{RootDir: dir}); err != nil {
				t.Fatalf("Execute: %v", err)
			}

			got, err := os.ReadFile(envFile)
			if err != nil {
				t.Fatalf("read env capture: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("WEFT_TASK_TOKEN seen by child = %q, want %q", string(got), tc.want)
			}
		})
	}
}

// TestReviewEngineFactoryEmptyTaskSpecIsTyped pins that an empty task spec is
// refused with the typed sentinel, not the raw JSON decoder error.
func TestReviewEngineFactoryEmptyTaskSpecIsTyped(t *testing.T) {
	engine, err := EngineFactoryFromRegistry(reviewTokenRegistry(t, filepath.Join(t.TempDir(), "unused")))("review-pi")
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	_, execErr := engine.Execute(context.Background(), executor.TaskLease{TaskID: "t", TaskSpec: nil}, &executor.Workspace{RootDir: t.TempDir()})
	if !errors.Is(execErr, ErrEmptyTaskSpec) {
		t.Fatalf("empty spec error = %v, want errors.Is(ErrEmptyTaskSpec)", execErr)
	}
	if strings.Contains(execErr.Error(), "unexpected end of JSON input") {
		t.Fatalf("empty spec surfaced the raw JSON decoder error: %v", execErr)
	}
}
