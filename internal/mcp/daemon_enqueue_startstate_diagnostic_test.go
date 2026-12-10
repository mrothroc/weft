package mcp_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// TestApplyPluginStartState_DeclineDiagnosticReachesTheCaller is the end-to-end
// arm for the actionable decline prose: the plugin composes a decline naming
// the offending status, the process and the states a dispatch may start at, and
// the host must hand that whole text to the caller. A host that flattened the
// message into a generic "declined" would leave the operator unable to act.
func TestApplyPluginStartState_DeclineDiagnosticReachesTheCaller(t *testing.T) {
	const pluginMessage = `workflow_start_state: status "in_progres" is not owned by this plugin and names no state in process "example"; available start states: failed, processing, queued`

	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{err: &transport.ProtocolError{
		Code:    daemonproto.CodeWorkflowStartDeclined,
		Message: pluginMessage,
		Details: map[string]any{
			daemonproto.ErrorKindDetailKey: daemonproto.ErrorKindWorkflowStartDeclined,
		},
	}}
	tool := startStatePluginTool(t, enqueuer, "processing", fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "decline-diagnostic-1",
		"executor": "test-exec",
		"workflow": "simple-pipeline",
	})
	if !result.IsError {
		t.Fatalf("expected the decline to refuse the enqueue; got success: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	if !strings.Contains(text, pluginMessage) {
		t.Errorf("the plugin's actionable decline text did not reach the caller verbatim.\nwant substring: %s\ngot: %s", pluginMessage, text)
	}
	if !strings.Contains(text, "decline-diagnostic-1") {
		t.Errorf("error %q must name the task", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the decline", enqueuer.lastReq.TaskID)
	}
}
