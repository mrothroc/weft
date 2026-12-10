package runcomposition

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestPoolRunStateKeyBearingFrames(t *testing.T) {
	for _, factory := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "capability_factory"}[factory], func(t *testing.T) {
			ref := executor.LeaseRef{Token: "grant", Generation: "generation"}
			run := executor.RunBinding{RunID: "run", Attempt: 1, Placement: "pool", ProviderAdmissionKey: "accepted-key", DispatchedAt: time.Now().UTC(), Lease: ref}
			binding := executor.LeaseBinding{Run: run, ExecutionID: "execution", TaskID: "task", Lease: ref}
			root := t.TempDir()
			directory, err := executor.RetainedSessionDirectory(root, run.RunID)
			if err != nil {
				t.Fatal(err)
			}
			received := false
			call := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == hostproto.MethodRunContract {
					return json.Marshal(hostproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, ExecutionSettingsVersion: 1, RunStateVersion: 1})
				}
				received = true
				var decoded coreproto.WorkerRunStateParams
				if err := hostproto.DecodeParams(raw, &decoded, coreproto.MethodWorkerRunState); err != nil {
					return nil, err
				}
				p, err := coreproto.DecodeWorkerRunStateParams(raw)
				if err != nil {
					return nil, err
				}
				if p.RunContractVersion != 2 || !p.Run.Equal(run) {
					t.Fatal("request lost binding representation")
				}
				c := coreproto.PoolStateContext(executor.RunStateContext{ScopeID: root, Subject: executor.RunStateSubject{Owner: "owner", Store: "store", TaskRef: "task"}, AuthorRef: "author", Workflow: executor.RunStateWorkflow{Name: "flow", SHA256: strings.Repeat("a", 64)}, ExecutionID: binding.ExecutionID, Run: run, SessionDirectory: directory})
				return hostproto.MarshalResult(coreproto.WorkerRunStateResult{WorkerExecutionBinding: coreproto.WorkerExecutionBinding{Run: &run, ExecutionID: binding.ExecutionID, Lease: &ref}, Version: 1, Operation: "context", Context: &c}, "worker")
			}
			ctx := executor.WithLeaseBinding(t.Context(), binding)
			var store executor.RunStateStore = NewPoolRunStateStore(call, binding)
			if factory {
				caps, err := (Capabilities{}).PoolCapabilityFactory(call)(ctx, executor.TaskLease{Run: run, TaskID: "task", ExecutionID: "execution", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, Contract: executor.TaskContract{ExecutionSettingsVersion: 1}, Workflow: &executor.WorkflowSpec{ProcessYAML: "process: {name: flow}\ninitial: work\nstates: [{name: work, executor_action: work}]\n"}})
				if err != nil {
					t.Fatal(err)
				}
				store = caps.RunStates
			}
			got, err := store.ExecutionContext(ctx)
			if err != nil {
				t.Fatalf("key-bearing pool run-state round trip refused: %v", err)
			}
			if !received || !got.Run.Equal(run) {
				t.Fatal("provider boundary was not reached with the original binding")
			}
		})
	}
}
