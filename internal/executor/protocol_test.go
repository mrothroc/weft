package executor

import (
	"encoding/json"
	"testing"
)

func TestProtocol_ActionConstants(t *testing.T) {
	actions := map[Action]string{
		ActionExecute: "execute", ActionProgress: "progress",
		ActionComplete: "complete", ActionFailed: "failed", ActionEscalate: "escalate",
	}
	for a, want := range actions {
		if string(a) != want {
			t.Errorf("Action %v = %q, want %q", a, string(a), want)
		}
	}
}

func TestProtocol_ExecuteRequestRoundTrip(t *testing.T) {
	req := ExecuteRequest{Action: ActionExecute, TaskID: "t_123", Quest: json.RawMessage(`{"task":{"id":"t_123"}}`)}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got ExecuteRequest
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Action != ActionExecute {
		t.Errorf("Action = %q, want %q", got.Action, ActionExecute)
	}
}

func TestProtocol_ProgressEventRoundTrip(t *testing.T) {
	ev := ProgressEvent{Action: ActionProgress, TaskID: "t_123", Percentage: 50, Message: "Halfway"}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got ProgressEvent
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Percentage != 50 {
		t.Errorf("Percentage = %d, want 50", got.Percentage)
	}
}

func TestProtocol_CompleteEventRoundTrip(t *testing.T) {
	ev := CompleteEvent{Action: ActionComplete, TaskID: "t_123",
		Evidence: []Evidence{{Type: EvidenceTypeTestResult, Content: "PASS", Source: "go test"}}}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got CompleteEvent
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(got.Evidence) != 1 {
		t.Fatalf("Evidence count = %d, want 1", len(got.Evidence))
	}
}

func TestProtocol_FailedEventRoundTrip(t *testing.T) {
	ev := FailedEvent{Action: ActionFailed, TaskID: "t_123", Reason: "compilation failed", AttemptCount: 2}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got FailedEvent
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Reason != "compilation failed" {
		t.Errorf("Reason = %q", got.Reason)
	}
	if got.AttemptCount != 2 {
		t.Errorf("AttemptCount = %d, want 2", got.AttemptCount)
	}
}

func TestProtocol_EscalateEventRoundTrip(t *testing.T) {
	ev := EscalateEvent{Action: ActionEscalate, TaskID: "t_123",
		Question: "Which approach?", Options: []string{"A", "B"}, Metadata: map[string]string{"worktree_path": "/tmp/t_123"}}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got EscalateEvent
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(got.Options) != 2 {
		t.Errorf("Options count = %d, want 2", len(got.Options))
	}
	if got.Metadata["worktree_path"] != "/tmp/t_123" {
		t.Errorf("Metadata[worktree_path] = %q, want %q", got.Metadata["worktree_path"], "/tmp/t_123")
	}
}

func TestProtocol_MessageEnvelopeDispatch(t *testing.T) {
	raw := `{"action": "progress", "task_id": "t_123"}`
	var env MessageEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if env.Action != ActionProgress {
		t.Errorf("Action = %q, want %q", env.Action, ActionProgress)
	}
}
