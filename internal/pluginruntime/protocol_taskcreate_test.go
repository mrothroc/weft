package pluginruntime

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
)

func TestNewProtocolTaskCreatorNilRouter(t *testing.T) {
	if NewProtocolTaskCreator(nil) != nil {
		t.Fatal("NewProtocolTaskCreator(nil) returned non-nil")
	}
}

func TestProtocolTaskCreatorCreateTaskRoundTrips(t *testing.T) {
	router, _ := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodTaskCreate {
			t.Fatalf("unexpected daemon method %q", req.Method)
		}
		var params daemon.TaskCreateParams
		decodeTestParams(t, *req, &params)
		if params.ContainerID != "project-1" {
			t.Fatalf("container_id = %q, want project-1", params.ContainerID)
		}
		if params.Title != "Do the thing" {
			t.Fatalf("title = %q", params.Title)
		}
		if params.Description != "full prompt" {
			t.Fatalf("description = %q", params.Description)
		}
		if params.Priority != "medium" {
			t.Fatalf("priority = %q", params.Priority)
		}
		return marshalTestResult(t, daemon.TaskCreateResult{TaskID: "task-123"}), nil, nil
	})

	creator := NewProtocolTaskCreator(router)
	taskID, err := creator.CreateTask(t.Context(), "project-1", "Do the thing", "full prompt", "medium")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if taskID != "task-123" {
		t.Fatalf("taskID = %q, want task-123", taskID)
	}
}
