package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

func validateRangeInput(input DispatchInput) error {
	if input.StageRange == nil {
		return nil
	}
	if _, err := worker.ParseWorkflowRange(input.StageRange.Entry + ".." + input.StageRange.End); err != nil {
		return err
	}
	reason := ""
	if input.Placement != "adhoc" {
		reason = "RANGE_PLACEMENT_UNSUPPORTED"
	} else if input.TaskID == "" {
		reason = "RANGE_TASK_REQUIRED"
	}
	if reason != "" {
		return &worker.RangeError{Reason: reason}
	}
	return nil
}
func (p *PreparedDispatch) prepareRange(ctx context.Context) (*daemonproto.TaskRangePosition, error) {
	if p.input.StageRange == nil {
		return nil, nil
	}
	requested, err := worker.ParseWorkflowRange(p.input.StageRange.Entry + ".." + p.input.StageRange.End)
	if err != nil {
		return nil, err
	}
	if p.workflow == nil {
		return nil, &worker.RangeError{Reason: "RANGE_WORKFLOW_REQUIRED", Entry: requested.Entry, End: requested.End}
	}
	def, err := process.ParseProcessYAML([]byte(p.workflow.ProcessYAML))
	if err != nil {
		return nil, err
	}
	p.rangePlan, err = worker.CompileWorkflowRange(def, requested)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(daemonproto.TaskRangePositionParams{Version: daemonproto.TaskRangePositionVersion, TaskID: p.input.TaskID})
	if err != nil {
		return nil, err
	}
	raw, err = p.service.deps.Adhoc.TaskCall(ctx, daemonproto.MethodTaskRangePosition, raw)
	if err != nil {
		var restart interface{ DaemonRestartRequired() bool }
		if errors.As(err, &restart) && restart.DaemonRestartRequired() {
			return nil, err
		}
		var protocol *transport.ProtocolError
		if errors.As(err, &protocol) && (protocol.Code == "METHOD_NOT_FOUND" || protocol.Code == "UNKNOWN_METHOD" || protocol.Details[daemonproto.ErrorKindDetailKey] == daemonproto.ErrorKindMethodNotFound) {
			return nil, &worker.RangeError{Reason: "RANGE_POSITION_UNAVAILABLE", Entry: requested.Entry, End: requested.End}
		}
		return nil, err
	}
	position, err := daemonproto.DecodeTaskRangePositionResult(raw)
	if err != nil {
		return nil, err
	}
	fingerprint, err := daemonproto.WorkflowDefinitionFingerprint(def)
	if err != nil {
		return nil, err
	}
	if position.TaskID != p.input.TaskID || position.StoreID != p.storeID || position.ProcessName != def.Name || position.DefinitionFingerprint != fingerprint {
		return nil, &worker.RangeError{Reason: "RANGE_POSITION_UNAVAILABLE", Entry: requested.Entry, End: requested.End}
	}
	p.rangePosition = &position
	return &position, nil
}
func (p *PreparedDispatch) checkRangeStart() error {
	if p.input.StageRange == nil {
		return nil
	}
	if p.rangePlan == nil {
		return &worker.RangeError{Reason: "RANGE_WORKFLOW_REQUIRED"}
	}
	if p.workflow.StartState != p.rangePlan.Range.Entry {
		return &worker.RangeError{Reason: "RANGE_START_MISMATCH", ProcessName: p.workflow.ProcessName, Entry: p.rangePlan.Range.Entry, End: p.rangePlan.Range.End, Current: p.workflow.StartState, ValidStates: append([]string(nil), p.rangePlan.ValidStates...)}
	}
	return nil
}

func (p *PreparedDispatch) applyRangePosition(ctx context.Context, wf *WorkflowEnqueueSpec, position daemonproto.TaskRangePosition) error {
	answer, err := p.service.deps.WorkflowStartStateResolver.ResolveWorkflowStartState(ctx, WorkflowStartStateRequest{TaskID: p.input.TaskID, Status: &position.Status, RecordedState: position.RecordedState})
	if err != nil {
		return err
	}
	if err = CheckStartStateProcessAgreement(p.input.TaskID, p.workflow.ProcessName, answer.ProcessName); err != nil {
		return err
	}
	def, err := process.ParseProcessYAML([]byte(wf.ProcessYAML))
	if err != nil {
		return err
	}
	if _, ok := def.States[answer.StartState]; !ok {
		return fmt.Errorf("range mapping returned undeclared state %q", answer.StartState)
	}
	wf.StartState = answer.StartState
	return nil
}
