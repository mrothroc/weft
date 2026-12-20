package pluginserver

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func validateTaskWorkflow(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	req, err := daemonproto.DecodeTaskWorkflowRequest(raw)
	if err != nil {
		return nil, workerProtocolError("INVALID_PARAMS", err.Error())
	}
	def, err := service.ParseValidatedProcess([]byte(req.YAML), "selected workflow")
	if err != nil || def.Name() != req.Process {
		return nil, workerProtocolError("INVALID_PARAMS", "invalid selected workflow")
	}
	result := daemonproto.TaskWorkflowResult{Version: 1, Process: def.Name(), Verdict: "compatible"}
	if err := service.ValidateTaskWorkflow(def); err != nil {
		result.Verdict = "incompatible"
		result.Reason = daemonproto.WorkflowStatusUnmappable
		result.Remedy = err.Error()
	}
	return json.Marshal(result)
}
