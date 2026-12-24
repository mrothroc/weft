package daemoncontract_test

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestWorkflowStartStateMissingTaskEmitsTaskNotFound(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	for name, version := range map[string]int{"ordinary": 0, "fresh": daemonproto.AdhocEntryVersion} {
		t.Run(name, func(t *testing.T) {
			resp := h.Call(daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: "absent", Status: stringPtr("todo"), AdhocEntryVersion: version})
			pe := resp.Error
			if len(resp.Result) != 0 || pe == nil || pe.Code != daemonproto.CodeWorkflowStartTaskNotFound {
				t.Fatalf("want workflow_start_task_not_found, got %#v result=%s", pe, resp.Result)
			}
			if kind := pe.Details[daemonproto.ErrorKindDetailKey]; kind != daemonproto.ErrorKindWorkflowStartTaskNotFound {
				t.Fatalf("code=%s kind=%v, want workflow_start_task_not_found", pe.Code, kind)
			}
			var missing *daemonproto.WorkflowStartTaskNotFoundError
			if !errors.As(daemonproto.DecodeWorkflowStartStateError(pe), &missing) {
				t.Fatal("missing task did not decode")
			}
		})
	}
}

func TestWorkflowStartStateInvalidDefinitionDeclines(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	id := h.seedTask(t, "broken", model.TaskStatusTodo)
	writeProjectProcessFile(t, h.root, "process: [")
	resp := h.Call(daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: id, Status: stringPtr("todo")})
	pe := resp.Error
	if len(resp.Result) != 0 || pe == nil || pe.Code != daemonproto.CodeWorkflowStartDeclined ||
		pe.Details[daemonproto.ErrorKindDetailKey] != daemonproto.ErrorKindWorkflowStartDeclined ||
		pe.Details[daemonproto.DeclineReasonDetailKey] != daemonproto.DeclineReasonWorkflowUnresolved {
		t.Fatalf("want unresolved decline, got %#v result=%s", pe, resp.Result)
	}
	assertLateEntryStatusUnchanged(t, h, id, model.TaskStatusTodo)
}
