//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
)

func TestDispatchExecutorTimeoutFrozen(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "enqueue", true: "redispatch"}[redispatch], func(t *testing.T) {
			service, collaborators := newService(t)
			cfg := dispatch.ConfigSnapshot{ExecutionTimeout: 30 * time.Minute}
			if err := json.Unmarshal([]byte(`{"engine":{"adapter":"codex","execution_timeout":5400000000000}}`), &cfg.ExecutorDefaults); err != nil {
				t.Fatal(err)
			}
			if redispatch {
				prepared, err := service.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model"}, cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer prepared.FinalizeSession(t.Context())
				if _, err := prepared.Submit(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				prepared, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Executor: "engine", Force: true}, cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer prepared.FinalizeSession(t.Context())
				if _, err := prepared.Submit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if len(collaborators.requests) != 1 || collaborators.requests[0].Contract.ExecutionTimeout != "1h30m0s" {
				t.Fatalf("selected executor timeout not frozen: %+v", collaborators.requests)
			}
		})
	}
}

type timeoutWitnessEngine struct {
	t     *testing.T
	base  executor.RuntimeEngine
	calls int
}

func (e *timeoutWitnessEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	if lease.Contract.ExecutionTimeout != 90*time.Second {
		e.t.Errorf("frozen ad hoc scalar=%s want 1m30s", lease.Contract.ExecutionTimeout)
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 85*time.Second || time.Until(deadline) > 90*time.Second {
		e.t.Errorf("ad hoc engine deadline=%v present=%v", deadline, ok)
	}
	return e.base.Execute(ctx, lease, ws)
}
func TestAdhocExecutorTimeoutFrozen(t *testing.T) {
	_, engine, _, adhoc, deps := adhoctest.New(t, false)
	witness := &timeoutWitnessEngine{t: t, base: engine}
	adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) { return witness, nil }
	cfg := dispatch.ConfigSnapshot{ExecutionTimeout: 30 * time.Second}
	if err := json.Unmarshal([]byte(`{"fixture":{"execution_timeout":90000000000}}`), &cfg.ExecutorDefaults); err != nil {
		t.Fatal(err)
	}
	prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), adhoctest.Input(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	// Mutation after preparation must not change the admitted scalar or attempt.
	entry := cfg.ExecutorDefaults["fixture"]
	if err := json.Unmarshal([]byte(`{"execution_timeout":1000000000}`), &entry); err != nil {
		t.Fatal(err)
	}
	if _, err := prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if witness.calls != 1 {
		t.Fatalf("engine calls=%d", witness.calls)
	}
}
