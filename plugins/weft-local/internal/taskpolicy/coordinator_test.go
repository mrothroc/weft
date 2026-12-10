package taskpolicy

import "testing"

func TestCoordinatorAgentID(t *testing.T) {
	if CoordinatorAgentID != "*coordinator*" {
		t.Fatalf("CoordinatorAgentID = %q, want %q", CoordinatorAgentID, "*coordinator*")
	}
}

func TestIsCoordinatorOverride(t *testing.T) {
	cases := []struct {
		agentID string
		want    bool
	}{
		{CoordinatorAgentID, true},
		{"*coordinator*", true},
		{"agent-1", false},
		{"", false},
		{"coordinator", false},
	}
	for _, c := range cases {
		if got := IsCoordinatorOverride(c.agentID); got != c.want {
			t.Errorf("IsCoordinatorOverride(%q) = %v, want %v", c.agentID, got, c.want)
		}
	}
}

func TestCanOverrideClaimOwner(t *testing.T) {
	cases := []struct {
		name      string
		claimedBy string
		agentID   string
		want      bool
	}{
		{"owner matches", "agent-1", "agent-1", true},
		{"coordinator overrides other owner", "agent-1", CoordinatorAgentID, true},
		{"coordinator overrides empty owner", "", CoordinatorAgentID, true},
		{"non-owner non-coordinator denied", "agent-1", "agent-2", false},
		{"empty owner non-coordinator denied", "", "agent-2", false},
	}
	for _, c := range cases {
		if got := CanOverrideClaimOwner(c.claimedBy, c.agentID); got != c.want {
			t.Errorf("%s: CanOverrideClaimOwner(%q, %q) = %v, want %v",
				c.name, c.claimedBy, c.agentID, got, c.want)
		}
	}
}
