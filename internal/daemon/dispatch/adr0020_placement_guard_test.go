package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// adr0020AdhocOnlyService can prepare an ad hoc run and nothing else: every ad
// hoc capability is present and no queue collaborator is. The counter records
// each call ad hoc preparation makes to the task owner.
func adr0020AdhocOnlyService(t *testing.T) (*Service, *atomic.Int64) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"fixture": []byte(resumedWorkflow)}))
	if err != nil {
		t.Fatal(err)
	}
	policy := resumedPolicy{}
	calls := &atomic.Int64{}
	return NewService(Deps{ProjectRoot: root, ProcessResolver: resolver, Hydration: &DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}, WorkflowStartStateResolver: policy, PrerequisitePolicy: func(context.Context, DispatchTask, bool) (PrerequisiteResult, error) {
		return PrerequisiteResult{MayBegin: true}, nil
	}, Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: resumedCapabilities{}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
		return nil, errors.New("execution not expected")
	}, TaskOwner: "fixture", TaskCall: func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		if method != daemonproto.MethodTaskAdhocContract {
			return nil, errors.New("unexpected policy call " + method)
		}
		return json.Marshal(daemonproto.NewAdhocContractResult(daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: root}, strings.Repeat("A", 43)))
	}}}), calls
}

// TestADR0020PlacementComesFromTheRequestOnly pins "Placement must not be
// inferred from credentials or storage mode". What the host happens to have
// available never selects a placement: an omitted placement stays pool even
// when only ad hoc execution could succeed, and an explicit ad hoc request is
// refused, never rerouted to the queue, when ad hoc execution is unavailable.
func TestADR0020PlacementComesFromTheRequestOnly(t *testing.T) {
	input := EnqueueInput{TaskID: "task", Executor: "fixture"}
	t.Run("control: the ad hoc-only host prepares an explicit ad hoc request", func(t *testing.T) {
		service, calls := adr0020AdhocOnlyService(t)
		prepared, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "adhoc", EnqueueInput: input}, ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		if prepared.pool != nil || prepared.input.Placement != "adhoc" || calls.Load() == 0 {
			t.Fatalf("explicit ad hoc request not prepared as ad hoc: placement=%q pool=%t owner_calls=%d", prepared.input.Placement, prepared.pool != nil, calls.Load())
		}
	})
	t.Run("omitted placement stays pool when only ad hoc could run", func(t *testing.T) {
		service, calls := adr0020AdhocOnlyService(t)
		omitted, omittedErr := service.PrepareDispatch(t.Context(), DispatchInput{EnqueueInput: input}, ConfigSnapshot{})
		if omittedErr == nil || omitted != nil {
			t.Fatalf("omitted placement was prepared on a host with no queue: %+v", omitted)
		}
		if calls.Load() != 0 {
			t.Fatalf("omitted placement reached ad hoc preparation (%d task-owner calls)", calls.Load())
		}
		_, poolErr := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "pool", EnqueueInput: input}, ConfigSnapshot{})
		if poolErr == nil || poolErr.Error() != omittedErr.Error() {
			t.Fatalf("omitted placement did not take the pool path: omitted=%v pool=%v", omittedErr, poolErr)
		}
	})
	t.Run("explicit ad hoc is refused, not queued, when ad hoc is unavailable", func(t *testing.T) {
		service := NewService(Deps{ProjectRoot: t.TempDir()})
		prepared, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "adhoc", EnqueueInput: input}, ConfigSnapshot{})
		if err == nil || err.Error() != "ad hoc execution capabilities unavailable" || prepared != nil {
			t.Fatalf("want the ad hoc refusal, got prepared=%+v err=%v", prepared, err)
		}
		_, poolErr := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "pool", EnqueueInput: input}, ConfigSnapshot{})
		if poolErr == nil || poolErr.Error() == err.Error() {
			t.Fatalf("fixture cannot tell the ad hoc refusal from the pool path: %v", poolErr)
		}
	})
	t.Run("an unknown placement is refused before either path", func(t *testing.T) {
		service, calls := adr0020AdhocOnlyService(t)
		prepared, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "cloud", EnqueueInput: input}, ConfigSnapshot{})
		var unregistered *daemonproto.UnregisteredPlacementError
		if !errors.As(err, &unregistered) || unregistered.Placement != "cloud" || prepared != nil || calls.Load() != 0 {
			t.Fatalf("unknown placement: prepared=%+v err=%v owner_calls=%d", prepared, err, calls.Load())
		}
		prepared, err = service.PrepareDispatch(t.Context(), DispatchInput{Placement: "Cloud", EnqueueInput: input}, ConfigSnapshot{})
		if err == nil || errors.As(err, &unregistered) || !strings.Contains(err.Error(), "placement must be pool, adhoc or a placement name") || prepared != nil || calls.Load() != 0 {
			t.Fatalf("malformed placement: prepared=%+v err=%v owner_calls=%d", prepared, err, calls.Load())
		}
	})
}
