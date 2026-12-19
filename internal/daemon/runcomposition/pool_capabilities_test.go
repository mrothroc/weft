package runcomposition

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestPoolExecutionFactoryNegotiatesCapturedRun(t *testing.T) {
	for _, patched := range []bool{false, true} {
		for _, support := range []bool{false, true} {
			calls := 0
			call := PoolCall(func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
				calls++
				if method != daemonproto.MethodRunContract {
					t.Errorf("factory performed state effects: %s", method)
				}
				value := daemonproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true}
				if patched {
					if string(p) != `{"stage_overrides_version":1}` {
						t.Fatalf("missing probe %s", p)
					}
					if support {
						value.StageOverridesVersion = 1
					}
				} else if string(p) != "{}" {
					t.Fatalf("changed legacy probe %s", p)
				}
				if support || patched {
					value.ExecutionSettingsVersion = 1
					value.RunStateVersion = 1
				}
				return json.Marshal(value)
			})
			lease := executor.TaskLease{ExecutionID: "execution", TaskID: "task", LeaseToken: "token", LeaseGeneration: "epoch", Run: executor.RunBinding{RunID: "run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "token", Generation: "epoch"}}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1}, Workflow: &executor.WorkflowSpec{ProcessYAML: "process: {name: sample}\ninitial: work\nstates:\n - {name: work, executor_action: work, execution: {}}\n"}}
			if patched {
				lease.Contract.ExecutionSettingsVersion = executor.StageOverridesVersion
				lease.Workflow.StageOverrides = process.StageOverrides{"work": {Options: map[string]string{"effort": "high"}}}
			}
			binding := executor.LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: lease.Run.Lease}
			factory := (Capabilities{}).PoolCapabilityFactory(call)
			capabilities, err := factory(executor.WithLeaseBinding(t.Context(), binding), lease)
			if (err == nil) != support || calls != 1 {
				t.Fatalf("runtime negotiation support=%t calls=%d err=%v", support, calls, err)
			}
			if support {
				next, err := factory(executor.WithLeaseBinding(t.Context(), binding), lease)
				if err != nil || capabilities.RunStates == nil || capabilities.RunStates == next.RunStates || capabilities.StageIdentityResolver == next.StageIdentityResolver || capabilities.ExecutionSettingsVersion != 1 {
					t.Fatalf("runtime attachments absent/shared: %+v next=%+v err=%v", capabilities, next, err)
				}
			}
		}
	}
}
