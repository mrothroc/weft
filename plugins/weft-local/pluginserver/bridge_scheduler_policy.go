package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (b *daemonDispatchMCPBackend) withPolicyTask(ctx context.Context, taskID string,
	taskFailure func(context.Context, string, error) error, read func(storage.Store, *model.Task) (json.RawMessage, error)) (out json.RawMessage, err error) {
	if selection := schedulerPolicySelection(ctx); selection != nil {
		raw, e := json.Marshal(selection)
		if e != nil {
			return nil, e
		}
		selected, e := daemonproto.DecodeSchedulerDispatchSelection(raw)
		if e != nil {
			return nil, e
		}
		if selected.Origin.WorkKey != taskID || selected.Origin.RepoRoot != b.root {
			return nil, daemonproto.LifecycleInvalid("scheduler_policy_selection")
		}
		port, ok := b.store.(storage.SchedulerDispatchPolicyStore)
		if !ok {
			return nil, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "scheduler policy storage is required", daemonproto.ErrorKindLifecycleRequired)
		}
		err = port.WithSchedulerPolicy(ctx, selected, func() time.Time { return time.Now().UTC() }, func(store storage.Store, task *model.Task) error { var e error; out, e = read(store, task); return e })
		var failure *storage.SchedulerTaskReadError
		if errors.As(err, &failure) {
			return nil, taskFailure(ctx, taskID, failure.Err)
		}
		return out, err
	}
	task, e := b.taskSvc.Get(ctx, taskID)
	if e != nil || task == nil {
		return nil, taskFailure(ctx, taskID, e)
	}
	return read(b.store, task)
}

func prerequisiteTaskFailure(ctx context.Context, taskID string, err error) error {
	if schedulerPolicySelection(ctx) != nil {
		return err
	}
	if err == nil || errors.Is(err, model.ErrNotFound) {
		return workerProtocolError("NOT_FOUND", fmt.Sprintf("task %s not found", taskID))
	}
	return workerProtocolError("INTERNAL", fmt.Sprintf("load task %s: %v", taskID, err))
}

type schedulerPolicyContextKey struct{}

func schedulerPolicySelection(ctx context.Context) *daemonproto.SchedulerDispatchSelection {
	p, _ := ctx.Value(schedulerPolicyContextKey{}).(*daemonproto.SchedulerDispatchSelection)
	return p
}
func (b *daemonSchedulerBackend) readSchedulerPolicy(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams) (json.RawMessage, error) {
	query := p.Policy
	ctx = context.WithValue(ctx, schedulerPolicyContextKey{}, &query.Selection)
	var raw json.RawMessage
	var err error
	switch query.Kind {
	case "workflow_start_state":
		raw, err = b.policy.handleWorkflowStartState(ctx, query.Parameters)
	case "prerequisite_check":
		raw, err = b.policy.handlePrerequisiteCheck(ctx, query.Parameters)
	default:
		return nil, daemonproto.LifecycleInvalid("scheduler_policy_kind")
	}
	if err != nil {
		return nil, err
	}
	digest, err := daemonproto.DispatchRequestDigest(query.Parameters)
	if err != nil {
		return nil, err
	}
	return schedulerResult(daemonproto.MethodSchedulerDispatchReconcile, p, daemonproto.SchedulerDispatchReconcileResult{Version: 1, ProviderNamespace: p.ProviderNamespace, RepoRoot: p.RepoRoot, Observations: []daemonproto.SchedulerDispatchObservation{}, Complete: true, Policy: &daemonproto.SchedulerDispatchPolicyResult{Selection: query.Selection, Kind: query.Kind, InputDigest: digest, Result: raw}})
}
