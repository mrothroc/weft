package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type workflowTransport struct {
	directGateTransport
	reply string
	calls int
}

func (w *workflowTransport) Send(_ context.Context, req *Request) (*Response, error) {
	w.calls++
	if req.Component != "storage" || req.Method != daemonproto.MethodValidateTaskWorkflow {
		return nil, errors.New("wrong route")
	}
	got, err := daemonproto.DecodeTaskWorkflowRequest(req.Params)
	if err != nil || got.YAML != "original" || got.Process != "demo" {
		return nil, errors.New("wrong snapshot")
	}
	return &Response{Result: json.RawMessage(w.reply)}, nil
}

func TestStorageWorkflowValidation(t *testing.T) {
	for _, tc := range []struct{ name, reply, want string }{
		{"compatible", `{"version":1,"process":"demo","verdict":"compatible"}`, ""},
		{"wrong process", `{"version":1,"process":"other","verdict":"compatible"}`, "workflow_validation_unavailable"},
		{"malformed", `{}`, "workflow_validation_unavailable"},
		{"declined", `{"version":1,"process":"demo","verdict":"incompatible","reason":"workflow_status_unmappable","remedy":"add a state"}`, "workflow_status_unmappable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m Manifest
			if err := json.Unmarshal([]byte(`{"name":"fixture","components":{"storage":{"enabled":true,"capabilities":[{"name":"storage:task-workflow-validation-v1"}]}}}`), &m); err != nil {
				t.Fatal(err)
			}
			pm := NewPluginManager()
			tr := &workflowTransport{reply: tc.reply}
			pm.InsertTestPlugin("fixture", &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: &m}, State: StateActive, ActiveComps: map[string]bool{"storage": true}, Transport: tr})
			err := NewComponentRouter(pm).ValidateTaskWorkflow(t.Context(), "demo", "original")
			var refusal *TaskWorkflowRefusal
			if tr.calls != 1 || (tc.want == "" && err != nil) || (tc.want != "" && (!errors.As(err, &refusal) || refusal.Reason() != tc.want)) {
				t.Fatalf("calls=%d err=%v", tr.calls, err)
			}
		})
	}
}
