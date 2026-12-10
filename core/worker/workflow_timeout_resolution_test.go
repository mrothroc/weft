package worker

import (
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestResolvedStageExecutionTimeout(t *testing.T) {
	author, reviewer, stage := 60*time.Minute, 70*time.Minute, 90*time.Minute
	base := &executor.TaskLease{RequiredEngine: "author", Contract: executor.TaskContract{ExecutionTimeout: 30 * time.Minute, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"author": {Adapter: "codex", ExecutionTimeout: &author}, "reviewer": {Adapter: "pi", ExecutionTimeout: &reviewer}, "default": {Adapter: "pi"}}}}
	for _, tc := range []struct {
		name     string
		settings *process.ExecutionSettings
		want     time.Duration
	}{
		{"StageWins", &process.ExecutionSettings{ExecutionTimeout: &stage}, stage},
		{"SelectedExecutorWins", &process.ExecutionSettings{Engine: "reviewer"}, reviewer},
		{"DaemonFallback", &process.ExecutionSettings{Engine: "default"}, 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvedStageSettings(base, tc.settings)
			if err != nil {
				t.Fatal(err)
			}
			if got.ExecutionTimeout != tc.want {
				t.Fatalf("got %s want %s", got.ExecutionTimeout, tc.want)
			}
		})
	}
}
