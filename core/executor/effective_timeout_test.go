package executor

import (
	"context"
	"testing"
	"time"
)

func TestResolveExecutionTimeout(t *testing.T) {
	longer, shorter, engine := 90*time.Minute, time.Minute, 60*time.Minute
	for _, tc := range []struct {
		name           string
		stage, engine  *time.Duration
		fallback, want time.Duration
	}{
		{"StageWins", &longer, &engine, 30 * time.Minute, longer},
		{"ShorterStageWins", &shorter, &engine, 30 * time.Minute, shorter},
		{"ExecutorWins", nil, &engine, 30 * time.Minute, engine},
		{"ShorterExecutorWins", nil, &shorter, 30 * time.Minute, shorter},
		{"DaemonFallback", nil, nil, 30 * time.Minute, 30 * time.Minute},
		{"LegacyUncapped", nil, nil, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := ResolveExecutionTimeout(nil, tc.stage, tc.engine, tc.fallback); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}
func TestResolveExecutionTimeoutSource(t *testing.T) {
	run, stage, engine, fallback := 5*time.Minute, 90*time.Minute, time.Hour, 30*time.Minute
	for _, tc := range []struct {
		name                                 string
		run, stageOverride, executorOverride *time.Duration
		daemonDefault                        time.Duration
		want                                 time.Duration
		wantSource                           TimeoutSource
	}{
		{"PerRunFlagWins", &run, &stage, &engine, fallback, run, TimeoutSourcePerRunFlag},
		{"StageWins", nil, &stage, &engine, fallback, stage, TimeoutSourceStage},
		{"ExecutorWins", nil, nil, &engine, fallback, engine, TimeoutSourceExecutor},
		{"DaemonDefault", nil, nil, nil, fallback, fallback, TimeoutSourceDaemonDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, source := ResolveExecutionTimeoutSource(tc.run, tc.stageOverride, tc.executorOverride, tc.daemonDefault)
			if got != tc.want || source != tc.wantSource {
				t.Fatalf("got (%s, %s) want (%s, %s)", got, source, tc.want, tc.wantSource)
			}
			if withRun, _ := ResolveExecutionTimeout(tc.run, tc.stageOverride, tc.executorOverride, tc.daemonDefault); withRun != tc.want {
				t.Fatalf("ResolveExecutionTimeout = %s want %s", withRun, tc.want)
			}
		})
	}
}

func TestExecutionAttemptMetadataSurvivesDerivedContext(t *testing.T) {
	ctx, release := ExecutionAttemptContext(t.Context(), 0)
	defer release()
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if timeout, owned := ExecutionAttemptTimeout(child); !owned || timeout != 0 {
		t.Fatalf("timeout=%s owned=%v", timeout, owned)
	}
	if _, ok := child.Deadline(); ok {
		t.Fatal("uncapped attempt gained deadline")
	}
}
