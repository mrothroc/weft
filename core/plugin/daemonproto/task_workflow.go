package daemonproto

import (
	"encoding/json"
	"errors"
	"strings"
)

const (
	MethodValidateTaskWorkflow = "validate_task_workflow"
	TaskWorkflowCapability     = "storage:task-workflow-validation-v1"
	WorkflowStatusUnmappable   = "workflow_status_unmappable"
)

type TaskWorkflowRequest struct {
	Version int    `json:"version"`
	Process string `json:"process"`
	YAML    string `json:"yaml"`
}

type TaskWorkflowResult struct {
	Version int    `json:"version"`
	Process string `json:"process"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
	Remedy  string `json:"remedy,omitempty"`
}

func DecodeTaskWorkflowRequest(raw json.RawMessage) (TaskWorkflowRequest, error) {
	var r TaskWorkflowRequest
	if err := DecodeClosed(raw, &r); err != nil || r.Version != 1 || strings.TrimSpace(r.Process) == "" || strings.TrimSpace(r.YAML) == "" {
		return TaskWorkflowRequest{}, errors.New("invalid task workflow request")
	}
	return r, nil
}

func DecodeTaskWorkflowResult(raw json.RawMessage, process string) (TaskWorkflowResult, error) {
	var r TaskWorkflowResult
	if err := DecodeClosed(raw, &r); err == nil && r.Version == 1 && r.Process == process && process != "" {
		switch r.Verdict {
		case "compatible":
			if r.Reason == "" && r.Remedy == "" {
				return r, nil
			}
		case "incompatible":
			if r.Reason == WorkflowStatusUnmappable && strings.TrimSpace(r.Remedy) != "" && len(r.Remedy) <= 4096 && !strings.ContainsAny(r.Remedy, "\n\r\x1b") {
				return r, nil
			}
		}
	}
	return TaskWorkflowResult{}, errors.New("invalid task workflow result")
}
