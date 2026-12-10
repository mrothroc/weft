package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon"
)

func TestSchedulerEffectiveTimeoutExecutionAndRenewal(t *testing.T) {
	for _, timeout := range []time.Duration{3 * time.Second, 45 * time.Second} {
		t.Run(timeout.String(), func(t *testing.T) {
			f := newNativeProducerFixture(t)
			id := f.task("selected timeout")
			var definition daemon.ExecutorDefinition
			raw, err := json.Marshal(map[string]any{"name": "engine", "adapter": "fixture", "max_concurrent": 1, "execution_timeout": int64(timeout)})
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &definition); err != nil {
				t.Fatal(err)
			}
			f.deps.BootConfig.ExecutionTimeout = 30 * time.Second
			f.deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"engine": {Adapter: "fixture", ExecutionTimeout: definition.ExecutionTimeout}}
			f.pass(1)
			b, lease, authority := f.clockedLease(t, nil)
			if lease.TaskID != id || lease.Contract.ExecutionTimeout != timeout {
				t.Fatalf("selected timeout lost: %+v", lease.Contract)
			}
			engine := nativeProducerEngine(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				cap, ok := executor.ExecutionAttemptTimeout(ctx)
				if !ok || cap != timeout {
					return gate.StageOutput{}, errors.New("worker did not use selected timeout")
				}
				deadline, ok := ctx.Deadline()
				if !ok || deadline.After(time.Now().Add(timeout)) {
					return gate.StageOutput{}, errors.New("execution deadline missing or too long")
				}
				return gate.StageOutput{Data: "completed before cap"}, nil
			})
			_, done := f.runOnce(t, b, lease, authority, engine, &nativeRetryGate{})
			out := nativeAwait(t, done)
			if out.err != nil || !out.observation.Terminal.Confirmed {
				t.Fatalf("selected run failed: %+v %v", out.observation.Terminal, out.err)
			}
			// Renewal authority now belongs to the worker lease, not the deleted
			// local execution-timeout-plus-grace cutoff. It must have bootstrapped.
			if len(authority.acks) == 0 {
				t.Fatal("worker did not confirm renewal authority before executing")
			}
		})
	}
}
