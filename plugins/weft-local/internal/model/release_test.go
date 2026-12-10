package model

import (
	"encoding/json"
	"testing"
	"time"
)

// Moved from internal/model/model_test.go when the host Release alias bridge
// was deleted. Plugin internal/model is the canonical home for the Release
// entity; this guard test cohabitates with the canonical struct declaration.

func TestRelease_JSONRoundTrip(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	original := Release{
		ID:        "rel1234567890abc",
		ProjectID: "proj123456789abc",
		Name:      "v1.0.0",
		Status:    "planned",
		Labels:    []string{"milestone", "public"},
		CreatedAt: now,
		UpdatedAt: now,
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded Release
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if decoded.Name != original.Name {
		t.Errorf("Name = %q, want %q", decoded.Name, original.Name)
	}
	if len(decoded.Labels) != 2 || decoded.Labels[0] != "milestone" {
		t.Errorf("Labels = %v, want %v", decoded.Labels, original.Labels)
	}
}
