package cli

import (
	"context"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestWorkerBackendOpaqueTokenCharacterization(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "execution", TaskID: "actual-task", Lease: executor.LeaseRef{Token: "opaque-token", Generation: "opaque-generation"}}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	methods := []string{}
	b := &pluginWorkerBackend{router: processRecoveryFixtureRouter(t), routeFn: func(callCtx context.Context, method string, params, out any) error {
		got, ok := executor.LeaseBindingFromContext(callCtx)
		if !ok || !got.Equal(binding) {
			t.Fatal("host lost bound identity")
		}
		methods = append(methods, method)
		if method == daemonproto.MethodWorkerLease {
			*(out.(*daemonproto.WorkerLeaseResult)) = daemonproto.WorkerLeaseResult{TaskID: binding.TaskID, LeaseToken: binding.Lease.Token, ExecutionID: binding.ExecutionID}
			return nil
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var request struct {
			daemonproto.WorkerExecutionBinding
			LeaseToken string                        `json:"lease_token"`
			Record     executor.GateEvaluationRecord `json:"record"`
			Loss       executor.LeaseLoss            `json:"loss"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Fatal(err)
		}
		if method == daemonproto.MethodWorkerLeaseLost {
			if request.Loss.TaskID != binding.TaskID || request.Loss.Lease != binding.Lease || request.Loss.ExecutionID != binding.ExecutionID {
				t.Fatal("loss identities were conflated")
			}
			return nil
		}
		if request.Lease == nil || *request.Lease != binding.Lease || request.ExecutionID != binding.ExecutionID {
			t.Fatal("wire binding lost opaque ref")
		}
		if method == hostproto.MethodWorkerGateEvaluation {
			if request.Record.TaskID != binding.TaskID {
				t.Fatal("audit task ID replaced by token")
			}
		} else if request.LeaseToken != binding.Lease.Token {
			t.Fatal("host parsed token as task ID")
		}
		if method == daemonproto.MethodWorkerWorkflowState {
			*(out.(*daemonproto.WorkflowStateResult)) = daemonproto.WorkflowStateResult{State: "to"}
		}
		return nil
	}}
	lease, err := b.LeaseTask(ctx)
	if err != nil || lease.TaskID != binding.TaskID || lease.LeaseToken != binding.Lease.Token || lease.ExecutionID != binding.ExecutionID {
		t.Fatalf("lease identities lost: %+v %v", lease, err)
	}
	calls := []func() error{
		func() error { return b.AckTask(ctx, binding.Lease.Token) },
		func() error { return b.Progress(ctx, binding.Lease.Token, 50, "note") },
		func() error { return b.ReportOutput(ctx, binding.Lease.Token, "output") },
		func() error { return b.EnterWorkflowState(ctx, binding.Lease.Token, "from", "to") },
		func() error { return b.Complete(ctx, binding.Lease.Token, executor.RunResult{Success: true}) },
		func() error { return b.Fail(ctx, binding.Lease.Token, "failed") },
		func() error {
			return b.Escalate(ctx, binding.Lease.Token, executor.EscalationEvent{TaskID: binding.TaskID})
		},
		func() error {
			return b.RecordGateEvaluation(ctx, executor.GateEvaluationRecord{TaskID: binding.TaskID})
		},
		func() error {
			return b.ReportLeaseLoss(ctx, executor.LeaseLoss{TaskID: binding.TaskID, ExecutionID: binding.ExecutionID, Lease: binding.Lease, Reason: executor.LeaseLossExpired})
		},
	}
	for _, call := range calls {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	if len(methods) != 10 {
		t.Fatalf("host method coverage count=%d", len(methods))
	}
	wire := daemonproto.WorkerLeaseResultFromTaskLease(lease)
	roundtrip := wire.ToTaskLease()
	if roundtrip.TaskID != binding.TaskID || roundtrip.LeaseToken != binding.Lease.Token || roundtrip.ExecutionID != binding.ExecutionID {
		t.Fatal("lease conversion conflated identities")
	}
	carried := daemonproto.BindingFromContext(ctx)
	carried.Lease.Token = "mutated"
	if got, _ := executor.LeaseBindingFromContext(ctx); !got.Equal(binding) {
		t.Fatal("wire binding aliases captured identity")
	}
}
