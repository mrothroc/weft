package model

import (
	"encoding/json"
	"testing"
	"time"
)

// Moved from internal/model/model_test.go when the host
// Project alias bridge was deleted. Plugin internal/model is the canonical
// home for the Project entity; this guard test cohabitates with the
// canonical struct declaration.

func TestProject_JSONRoundTrip(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	original := Project{
		ID:          "abc123def4567890",
		Name:        "Test Project",
		Description: "A test project",
		Status:      "active",
		ProcessName: "software-engineering",
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded Project
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if decoded.ID != original.ID {
		t.Errorf("ID = %q, want %q", decoded.ID, original.ID)
	}
	if decoded.Name != original.Name {
		t.Errorf("Name = %q, want %q", decoded.Name, original.Name)
	}
	if decoded.Status != original.Status {
		t.Errorf("Status = %q, want %q", decoded.Status, original.Status)
	}
	if decoded.ProcessName != original.ProcessName {
		t.Errorf("ProcessName = %q, want %q", decoded.ProcessName, original.ProcessName)
	}
}
