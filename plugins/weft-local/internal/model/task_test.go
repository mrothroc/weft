package model

import (
	"encoding/json"
	"testing"
	"time"
)

// ---------- TaskStatus Constants ----------
//
// Moved from internal/model/model_test.go when the host Task alias bridge was deleted.
// Plugin internal/model is now the canonical home for the Task lifecycle
// status set; these guard tests cohabitate with the generator output.

func TestTaskStatusValues(t *testing.T) {
	tests := []struct {
		status TaskStatus
		want   string
	}{
		{TaskStatusTodo, "todo"},
		{TaskStatusClaimed, "claimed"},
		{TaskStatusNeedsDesign, "needs_design"},
		{TaskStatusDesignReady, "design_ready"},
		{TaskStatusReadyForImplementation, "ready_for_implementation"},
		{TaskStatusInProgress, "in_progress"},
		{TaskStatusVerified, "verified"},
		{TaskStatusReviewing, "reviewing"},
		{TaskStatusWaitingForHuman, "waiting_for_human"},
		{TaskStatusEscalated, "escalated"},
		{TaskStatusCompleted, "completed"},
		{TaskStatusCancelled, "cancelled"},
		{TaskStatusBlocked, "blocked"},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			if string(tc.status) != tc.want {
				t.Errorf("TaskStatus = %q, want %q", tc.status, tc.want)
			}
		})
	}
}

// ---------- SystemAgentID ----------

func TestSystemAgentID(t *testing.T) {
	if SystemAgentID != "system" {
		t.Errorf("SystemAgentID = %q, want %q", SystemAgentID, "system")
	}
}

// ---------- Task JSON round-trip ----------

func TestTask_JSONRoundTrip(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	claimedAt := now.Add(-time.Hour)
	original := Task{
		ID:                 "1234567890abcdef",
		ProjectID:          "abc123def4567890",
		Title:              "Test Task",
		Description:        "A test task",
		AcceptanceCriteria: "Tests pass",
		Status:             TaskStatusInProgress,
		Priority:           "high",
		ClaimedBy:          "agent-1",
		ClaimedAt:          &claimedAt,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded Task
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if decoded.ID != original.ID {
		t.Errorf("ID = %q, want %q", decoded.ID, original.ID)
	}
	if decoded.Status != original.Status {
		t.Errorf("Status = %q, want %q", decoded.Status, original.Status)
	}
	if decoded.ClaimedBy != original.ClaimedBy {
		t.Errorf("ClaimedBy = %q, want %q", decoded.ClaimedBy, original.ClaimedBy)
	}
	if decoded.ClaimedAt == nil {
		t.Fatal("ClaimedAt is nil after round-trip")
	}
	if !decoded.ClaimedAt.Equal(*original.ClaimedAt) {
		t.Errorf("ClaimedAt = %v, want %v", decoded.ClaimedAt, original.ClaimedAt)
	}
	if decoded.CompletedAt != nil {
		t.Errorf("CompletedAt should be nil, got %v", decoded.CompletedAt)
	}
}

// ---------- JSON tag presence: UpdateTaskData contains data fields only ----------

func TestUpdateTaskData_JSONContainsDataFieldsOnly(t *testing.T) {
	title := "new title"
	ut := UpdateTaskData{Title: &title}

	data, err := json.Marshal(ut)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("Unmarshal to map: %v", err)
	}

	if got, exists := m["title"]; !exists || got != title {
		t.Errorf("title = %v, present %v; want %q", got, exists, title)
	}
	if _, exists := m["status"]; exists {
		t.Error("status should not be present on UpdateTaskData")
	}
}

// ---------- WorkLog event type constants ----------

func TestWorkLogEventTypes(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"Claim", WorkLogEventClaim, "claim"},
		{"Progress", WorkLogEventProgress, "progress"},
		{"Complete", WorkLogEventComplete, "complete"},
		{"Release", WorkLogEventRelease, "release"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("got %q, want %q", tc.got, tc.want)
			}
		})
	}
}
