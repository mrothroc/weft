package runcomposition

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

type poolProcessObserver struct{ binding executor.LeaseBinding }

func (*poolProcessObserver) BeforeStart(context.Context, string) error                { return nil }
func (*poolProcessObserver) Started(context.Context, execproc.ProcessIdentity) error  { return nil }
func (*poolProcessObserver) Finished(context.Context, execproc.ProcessEvidence) error { return nil }

func TestPoolProcessObserverPrecedesFlatEarlyReturn(t *testing.T) {
	for _, tc := range []struct {
		name             string
		workflow, legacy bool
	}{
		{"flat", false, false}, {"flat_legacy_execution", false, true}, {"workflow", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := executor.LeaseRef{Token: "token", Generation: "epoch"}
			lease := executor.TaskLease{ExecutionID: "execution", TaskID: "task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, Run: executor.RunBinding{RunID: "run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref}}
			if !tc.legacy {
				lease.Contract.ExecutionSettingsVersion = 1
			}
			if tc.workflow {
				lease.Workflow = &executor.WorkflowSpec{ProcessYAML: "process: {name: sample}\ninitial: work\nstates:\n - {name: work, executor_action: work, execution: {}}\n"}
			}
			binding := executor.LeaseBinding{Run: lease.Run, Lease: ref, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID}
			ctx := executor.WithLeaseBinding(t.Context(), binding)
			calls := 0
			caps := Capabilities{ProcessObserverFactory: func(ctx context.Context, got executor.LeaseBinding) (execproc.ProcessObserver, error) {
				calls++
				current, ok := executor.LeaseBindingFromContext(ctx)
				if !ok || !current.Equal(binding) || !got.Equal(binding) {
					t.Fatal("process observer factory lost original acquisition")
				}
				return &poolProcessObserver{binding: got}, nil
			}}
			call := PoolCall(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				return json.Marshal(daemonproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, ExecutionSettingsVersion: 1, RunStateVersion: 1})
			})
			factory := caps.PoolCapabilityFactory(call)
			first, err := factory(ctx, lease)
			if err != nil || first.ProcessObserver == nil || calls != 1 {
				t.Fatalf("process observer missing before flat/workflow split: calls=%d err=%v", calls, err)
			}
			second, err := factory(ctx, lease)
			if err != nil || second.ProcessObserver == nil || second.ProcessObserver == first.ProcessObserver || calls != 2 {
				t.Fatal("process observers were shared between acquisitions")
			}
		})
	}
}

func TestPoolCompositionInstallsDurableProcessObserver(t *testing.T) {
	if NewCapabilities(nil).ProcessObserverFactory == nil {
		t.Fatal("pool composition omitted durable process observer factory")
	}
}
