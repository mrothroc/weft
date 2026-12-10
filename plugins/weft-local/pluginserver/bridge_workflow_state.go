package pluginserver

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func (b *daemonWorkerBackend) handleWorkflowState(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "workflow", (*daemonWorkerBackend).handleWorkflowState)
	}
	var p hostproto.BoundWorkerWorkflowStateParams
	if err := decodeWorkflowStateParams(params, &p); err != nil {
		return nil, err
	}
	var err error
	var taskID string
	ctx, taskID, err = b.executionTokenContext(ctx, p.WorkerExecutionBinding, p.LeaseToken)
	if err != nil {
		return nil, err
	}
	return enterWorkflowState(ctx, fixed.taskSvc, taskID, fixed.workerID, p.From, p.State)
}
func (b *daemonLifecycleBackend) handleWorkflowState(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeLifecycleWorkflowStateParams(params); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}
func enterWorkflowState(ctx context.Context, svc *service.TaskService, id, actor, from, state string) (json.RawMessage, error) {
	if id == "" || state == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "workflow state requires nonempty identifier and state")
	}
	if err := svc.EnterWorkflowState(ctx, id, actor, from, state); err != nil {
		var mismatch *service.TaskOwnerMismatch
		if errors.As(err, &mismatch) {
			return nil, workerOwnershipError(ctx, err, id)
		}
		attempted, _ := json.Marshal(map[string]string{"operation": "workflow_state", "from": from, "state": state})
		return nil, hostproto.EncodeProgressReportError(ctx, svc.RecordProgressFailure(ctx, id, 0, string(attempted), err))
	}
	return marshalWorkerResult(daemonproto.WorkflowStateResult{State: state})
}

// Missing from must not silently turn a legacy traversal into an initial entry.
func decodeWorkflowStateParams(params json.RawMessage, target any) error {
	if err := decodeWorkerParams(params, target); err != nil {
		return err
	}
	return daemonproto.RequireWorkflowStateFromParams(params, "from", "")
}
