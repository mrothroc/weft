package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestWorkflowStateEcho(t *testing.T) {
	for _, raw := range []string{`{"state":"working"}`, `{}`, `null`, `{"state":""}`, `{"state":"other"}`} {
		var result WorkflowStateResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		err := ValidateWorkflowStateEcho("working", result)
		if (err == nil) != (raw == `{"state":"working"}`) {
			t.Errorf("echo %s: %v", raw, err)
		}
	}
	if ValidateWorkflowStateEcho("", WorkflowStateResult{}) == nil {
		t.Fatal("empty state accepted")
	}
}
