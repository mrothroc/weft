//go:build unix

package worker

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestWorkerLoopStageModelRefusal(t *testing.T) {
	_, lease, _, _, _, state := preflightRunner(t, modelPreflightWorkflow, "compose")
	lease.Run.Placement = "pool"
	lease.LeaseTimeout = 5 * time.Minute
	lease.Contract.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "pi"}
	state.c.Run = lease.Run
	backend := &poolEffectBackend{lease: lease, polled: make(chan struct{})}
	runPoolEffects(t, backend, poolEffectProvisioner{trace: &backend.trace, root: t.TempDir()}, poolEffectEngine{trace: &backend.trace}, approvingGates(), func(loop *WorkerLoop) {
		loop.SetRunCapabilityFactory(func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
			return RunExecutionCapabilities{ExecutionSettingsVersion: 1, RunStates: &isolatedRunState{artifactRunState: *state}}, nil
		})
	})
	trace := backend.trace.snapshot()
	t.Logf("physical polling trace=%v reason=%s", trace, backend.failReason)
	if !strings.HasPrefix(backend.failReason, `STAGE_MODEL_REQUIRED: stage "compose"`) {
		t.Errorf("missing typed Fail: %q", backend.failReason)
	}
	count := 0
	for _, op := range trace {
		if op == "fail" {
			count++
		}
		if op == "provision" || op == "factory" || op == "engine" || op == "save" || op == "cleanup" || op == "complete" || op == "escalate" || strings.HasPrefix(op, "state:") {
			t.Errorf("effect before refusal: %s", op)
		}
	}
	if count != 1 || !slices.Contains(trace, "terminal:ack") {
		t.Errorf("not one confirmed failure: %v", trace)
	}
	effectBefore(t, trace, "renew:ack", "fail")
	effectBefore(t, trace, "terminal:ack", "delete")
}
