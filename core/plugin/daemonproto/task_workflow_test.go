package daemonproto

import "testing"

func TestTaskWorkflowWire(t *testing.T) {
	if MethodValidateTaskWorkflow != "validate_task_workflow" || TaskWorkflowCapability != "storage:task-workflow-validation-v1" {
		t.Fatal("wire identifiers changed")
	}
	req, err := DecodeTaskWorkflowRequest([]byte(`{"version":1,"process":"demo","yaml":"source"}`))
	if err != nil || req.YAML != "source" {
		t.Fatal(req, err)
	}
	for _, raw := range []string{`{"version":1,"process":"demo","verdict":"compatible"}`, `{"version":1,"process":"demo","verdict":"incompatible","reason":"workflow_status_unmappable","remedy":"repair"}`} {
		if _, err := DecodeTaskWorkflowResult([]byte(raw), req.Process); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{`{}`, `{"version":1,"process":"other","verdict":"compatible"}`, `{"version":1,"process":"demo","verdict":"incompatible"}`, `{"version":1,"process":"demo","verdict":"compatible","reason":"missing"}`, `{"version":2,"process":"demo","verdict":"compatible"}`} {
		if _, err := DecodeTaskWorkflowResult([]byte(raw), req.Process); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
