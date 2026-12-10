//go:build unix

package e2eutil

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// NativeWorker follows the existing native producer fixture's thin protocol
// client. All authority, reporting and policy decisions stay in real handlers.
type NativeWorker struct{ Provider *NativeProvider }

func (b *NativeWorker) route(ctx context.Context, method string, p, out any) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data, err := b.Provider.Call(ctx, method, raw)
	if err != nil {
		return cli.MapPluginWorkerError(ctx, err)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
func (b *NativeWorker) Register(ctx context.Context, id worker.WorkerIdentity) (out worker.RegisterResponse, err error) {
	err = b.route(ctx, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: id}, &out)
	return
}
func (b *NativeWorker) Heartbeat(ctx context.Context) (out worker.HeartbeatResponse, err error) {
	err = b.route(ctx, hostproto.MethodWorkerHeartbeat, nil, &out)
	return
}
func (b *NativeWorker) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return b.route(ctx, hostproto.MethodWorkerDeregister, nil, nil)
}
func (b *NativeWorker) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	leaser, _, _ := cli.NewPluginWorkerBackend(b.Provider.Router)
	return leaser.LeaseTask(ctx)
}
func (b *NativeWorker) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref {
		return worker.LeaseRenewal{}, errors.New("renewal lacks captured acquisition")
	}
	var out worker.LeaseRenewal
	err := b.route(ctx, daemonproto.MethodWorkerRenew, daemonproto.BindingFromContext(ctx), &out)
	if err == nil && (out.Lease != ref || !out.ExpiresAt.After(out.ServerTime)) {
		return out, errors.New("renewal lacks finite matching authority")
	}
	return out, daemonproto.DecodeRenewalError(ctx, err)
}
func (b *NativeWorker) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref {
		return errors.New("decline lacks captured acquisition")
	}
	return b.route(ctx, daemonproto.MethodWorkerDecline, daemonproto.BindingFromContext(ctx), nil)
}
func (b *NativeWorker) AckTask(ctx context.Context, token string) error {
	return b.route(ctx, hostproto.MethodWorkerAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token}, nil)
}
func (b *NativeWorker) Progress(ctx context.Context, token string, pct int, message string) error {
	return hostproto.DecodeProgressReportError(ctx, b.route(ctx, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: message}, nil))
}
func (b *NativeWorker) ReportOutput(ctx context.Context, token, output string) error {
	return b.route(ctx, hostproto.MethodWorkerOutput, hostproto.WorkerOutputParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Output: output}, nil)
}

func (b *NativeWorker) Complete(ctx context.Context, token string, result executor.RunResult) error {
	err := b.route(ctx, daemonproto.MethodWorkerComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Result: result}, nil)
	if err == nil {
		b.Provider.Terminals <- token
	}
	return err
}

func (b *NativeWorker) Fail(ctx context.Context, token, reason string) error {
	err := b.route(ctx, daemonproto.MethodWorkerFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason}, nil)
	if err == nil {
		b.Provider.Terminals <- token
	}
	return err
}

func (b *NativeWorker) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	err := b.route(ctx, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Event: event}, nil)
	if err == nil {
		b.Provider.Terminals <- token
	}
	return err
}

func (b *NativeWorker) LockTask(ctx context.Context, id, owner string) error {
	return b.route(ctx, hostproto.MethodDaemonLock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (b *NativeWorker) UnlockTask(ctx context.Context, id, owner string) error {
	return b.route(ctx, hostproto.MethodDaemonUnlock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (b *NativeWorker) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	var out daemonproto.WorkflowStateResult
	err := b.route(ctx, daemonproto.MethodWorkerWorkflowState, hostproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: token, From: from, State: to}}, &out)
	if err == nil {
		err = daemonproto.ValidateWorkflowStateEcho(to, out)
	}
	return hostproto.DecodeProgressReportError(ctx, err)
}
func (b *NativeWorker) RecordGateEvaluation(ctx context.Context, r executor.GateEvaluationRecord) error {
	return b.route(ctx, hostproto.MethodWorkerGateEvaluation, hostproto.WorkerGateEvaluationParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), Record: r}, nil)
}
func (b *NativeWorker) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	return b.route(ctx, daemonproto.MethodWorkerLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss}, nil)
}
