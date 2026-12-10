//go:build unix

package e2eutil

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// NativeReads delegates dispatch policy and hydration metadata to the selected
// native provider; the scheduler selection context is preserved.
type NativeReads struct{ Provider *NativeProvider }

func (r NativeReads) call(ctx context.Context, method string, p, out any) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data, err := r.Provider.Call(ctx, method, raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func (r NativeReads) Get(ctx context.Context, id string) (*dispatch.DispatchTask, error) {
	var out daemon.TaskGetResult
	if err := r.call(ctx, daemon.MethodTaskGet, daemon.TaskGetParams{TaskID: id}, &out); err != nil {
		return nil, err
	}
	if !out.Found || out.Task == nil {
		return nil, nil
	}
	v := out.Task
	return &dispatch.DispatchTask{ID: v.ID, Title: v.Title, Status: v.Status, ProjectID: v.ContainerID, ReleaseID: v.ScopeID}, nil
}
func (r NativeReads) ProjectProcessNameForTask(ctx context.Context, id string) (string, error) {
	var out daemon.TaskProjectProcessNameResult
	err := r.call(ctx, daemon.MethodTaskProjectProcessName, daemon.TaskProjectProcessNameParams{TaskID: id}, &out)
	return out.ProcessName, err
}
func (r NativeReads) ResolveWorkflowStartState(ctx context.Context, p dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	var out daemonproto.WorkflowStartStateResult
	err := r.policy(ctx, p.Scheduler, daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: p.TaskID, Status: p.Status, RecordedState: p.RecordedState}, &out)
	return dispatch.WorkflowStartStateAnswer{StartState: out.StartState, Source: out.Source, ProcessName: out.ProcessName}, err
}
func (r NativeReads) ReopenForRedispatch(context.Context, string, string, string) error {
	return errors.New("unexpected redispatch in scheduler fixture")
}
func (r NativeReads) RestoreEscalated(context.Context, string, string) error {
	return errors.New("unexpected restore in scheduler fixture")
}
func (r NativeReads) EscalatedState() string { return "escalated" }

func (r NativeReads) policy(ctx context.Context, selection *daemonproto.SchedulerDispatchSelection, kind string, p, out any) error {
	if selection == nil {
		return r.call(ctx, kind, p, out)
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	request := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selection.Origin.ProviderNamespace, RepoRoot: selection.Origin.RepoRoot, Limit: 1, Policy: &daemonproto.SchedulerDispatchPolicyRequest{Selection: *selection, Kind: kind, Parameters: raw}}
	var result json.RawMessage
	if e = r.call(ctx, daemonproto.MethodSchedulerDispatchReconcile, request, &result); e != nil {
		return e
	}
	decoded, e := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchReconcile, request, result)
	if e != nil {
		return e
	}
	return daemonproto.DecodeParams(decoded.(daemonproto.SchedulerDispatchReconcileResult).Policy.Result, out, "scheduler policy result")
}
