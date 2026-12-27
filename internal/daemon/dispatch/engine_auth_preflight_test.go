//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// readinessAdapter is an in-process adapter whose only readiness probe reports a
// fixed state. It never executes: the preflight must refuse before admission.
type readinessAdapter struct {
	state iexecutor.Readiness
	err   error
	calls int
}

func (a *readinessAdapter) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return nil, errors.New("readiness adapter must not execute")
}

func (a *readinessAdapter) ProbeReadiness(context.Context) (iexecutor.Readiness, error) {
	a.calls++
	return a.state, a.err
}

// blockingReadinessAdapter models a probe that exceeds its bound: it returns
// only when the bounded probe context is done.
type blockingReadinessAdapter struct{ calls int }

func (a *blockingReadinessAdapter) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return nil, errors.New("blocking readiness adapter must not execute")
}

func (a *blockingReadinessAdapter) ProbeReadiness(ctx context.Context) (iexecutor.Readiness, error) {
	a.calls++
	<-ctx.Done()
	return iexecutor.ReadinessUnknown, ctx.Err()
}

// plainAdapter has no readiness probe.
type plainAdapter struct{}

func (plainAdapter) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return nil, errors.New("plain adapter must not execute")
}

func probeRegistry(t *testing.T, name string, adapter iexecutor.Executor) *iexecutor.ExecutorRegistry {
	t.Helper()
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter(name, func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return adapter, nil })
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: name, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return registry
}

// AC1: a foreground ad hoc dispatch whose probe reports Unavailable refuses with
// ENGINE_AUTH_UNAVAILABLE before any admission row, lease, workspace, branch or
// task-status effect.
func TestAdhocDispatchRefusesWithoutEngineAuthBeforeEffects(t *testing.T) {
	root, engine, _, _, deps := adhoctest.New(t, false)
	adapter := &readinessAdapter{state: iexecutor.ReadinessUnavailable}
	deps.Registry = probeRegistry(t, "probe", adapter)

	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhoctest.Input())
	var refusal *iexecutor.EngineAuthUnavailableError
	if !errors.As(err, &refusal) {
		t.Fatalf("want typed ENGINE_AUTH_UNAVAILABLE, got %v", err)
	}
	if adapter.calls != 1 {
		t.Fatalf("probe calls = %d, want exactly 1", adapter.calls)
	}
	if len(engine.Roots()) != 0 {
		t.Fatalf("refusal launched the engine: %v", engine.Roots())
	}
	if refs := adhoctest.LeaseRefs(t, root); refs != "" {
		t.Fatalf("refusal created lease branches: %s", refs)
	}
	if rows := adhoctest.AdmissionRowCount(t, root); rows != 0 {
		t.Fatalf("refusal wrote %d admission rows", rows)
	}
	if got, code := dispatch.ClassifyOutcome(out, err); got != "refused" || code != 2 {
		t.Fatalf("outcome=%s code=%d, want refused/2", got, code)
	}
}

// AC1 (task-backed): the same refusal must leave the stored task unclaimed.
func TestAdhocDispatchAuthRefusalLeavesTaskUnclaimed(t *testing.T) {
	deps, _, engine := storedWorkflowFixture(t)
	policy := deps.Hydration.Lifecycle.(*adhoctest.RangeTaskPolicy)
	adapter := &readinessAdapter{state: iexecutor.ReadinessUnavailable}
	deps.Registry = probeRegistry(t, "probe", adapter)

	_, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{
		Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture"},
	})
	var refusal *iexecutor.EngineAuthUnavailableError
	if !errors.As(err, &refusal) {
		t.Fatalf("want typed ENGINE_AUTH_UNAVAILABLE, got %v", err)
	}
	if engine.calls != 0 {
		t.Fatalf("refusal launched the engine: %d calls", engine.calls)
	}
	for _, call := range policy.Calls {
		if call == "reserve" || call == "activate" {
			t.Fatalf("refusal claimed the task: %v", policy.Calls)
		}
	}
	if refs := adhoctest.LeaseRefs(t, deps.ProjectRoot); refs != "" {
		t.Fatalf("refusal created lease branches: %s", refs)
	}
}

// AC1 (non-project source): the readiness preflight runs before the keyed
// runtime store is ensured, so an unavailable engine leaves the runtime root's
// adhoc-states directory and the source untouched.
func TestAdhocNonProjectReadinessRefusalCreatesNoRuntimeState(t *testing.T) {
	root, deps := adhoctest.NonProject(t)
	adapter := &readinessAdapter{state: iexecutor.ReadinessUnavailable}
	deps.Registry = probeRegistry(t, "probe", adapter)
	resolved, err := adhocstate.Resolve(t.Context(), deps.Adhoc.RuntimeInputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Runtime {
		t.Fatalf("fixture source must be non-project: %+v", resolved)
	}

	_, err = dispatch.NewService(deps).Dispatch(t.Context(), adhoctest.Input())
	var refusal *iexecutor.EngineAuthUnavailableError
	if !errors.As(err, &refusal) {
		t.Fatalf("want typed ENGINE_AUTH_UNAVAILABLE, got %v", err)
	}
	if adapter.calls != 1 {
		t.Fatalf("probe calls = %d, want exactly 1", adapter.calls)
	}
	if _, statErr := os.Stat(resolved.StoreRoot); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("readiness refusal created the keyed runtime store %s: %v", resolved.StoreRoot, statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".weft")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("readiness refusal created the source .weft: %v", statErr)
	}
}

// AC2: an adapter without a probe proceeds unchanged.
func TestAdhocDispatchProceedsWithoutReadinessProbe(t *testing.T) {
	_, engine, _, _, deps := adhoctest.New(t, false)
	deps.Registry = probeRegistry(t, "plain", plainAdapter{})
	assertAdhocProceeds(t, deps, engine)
}

// AC2: Unknown, error and an exceeded bound all proceed unchanged.
func TestAdhocDispatchNonUnavailableProbeProceeds(t *testing.T) {
	cases := []struct {
		name    string
		adapter iexecutor.Executor
		state   iexecutor.Readiness
		bound   time.Duration
	}{
		{"unknown", &readinessAdapter{state: iexecutor.ReadinessUnknown}, iexecutor.ReadinessUnknown, 0},
		{"error", &readinessAdapter{err: errors.New("probe failed")}, iexecutor.ReadinessUnknown, 0},
		{"bounded", &blockingReadinessAdapter{}, iexecutor.ReadinessUnknown, 50 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, engine, _, _, deps := adhoctest.New(t, false)
			deps.Registry = probeRegistry(t, "probe", tc.adapter)
			deps.ReadinessProbeTimeout = tc.bound
			assertAdhocProceeds(t, deps, engine)
		})
	}
}

// A replay is already admitted: the preflight must not run (or refuse) again.
func TestAdhocDispatchReplaySkipsEngineAuthPreflight(t *testing.T) {
	_, engine, _, _, deps := adhoctest.New(t, false)
	adapter := &readinessAdapter{state: iexecutor.ReadinessReady}
	deps.Registry = probeRegistry(t, "probe", adapter)

	svc := dispatch.NewService(deps)
	input := adhoctest.Input()
	input.AdmissionKey = "replay-auth"
	first, err := svc.Dispatch(t.Context(), input)
	if err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	callsAfterFirst := adapter.calls
	adapter.state = iexecutor.ReadinessUnavailable

	second, err := svc.Dispatch(t.Context(), input)
	if !errors.Is(err, dispatch.ErrDispatchReplay) || second.RunID != first.RunID {
		t.Fatalf("replay = %+v, %v", second, err)
	}
	if adapter.calls != callsAfterFirst {
		t.Fatalf("replay ran the preflight: calls %d -> %d", callsAfterFirst, adapter.calls)
	}
	if len(engine.Roots()) != 1 {
		t.Fatalf("replay executed the engine: %d runs", len(engine.Roots()))
	}
}

func assertAdhocProceeds(t *testing.T, deps dispatch.Deps, engine *adhoctest.Engine) {
	t.Helper()
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhoctest.Input())
	if err != nil {
		t.Fatalf("run must proceed, got %v", err)
	}
	if out.Observation == nil || !out.Observation.Terminal.Confirmed {
		t.Fatalf("run did not complete: %+v", out.Observation)
	}
	if len(engine.Roots()) != 1 {
		t.Fatalf("engine runs = %d, want 1", len(engine.Roots()))
	}
}
