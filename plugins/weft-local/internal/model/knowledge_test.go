package model

import (
	"encoding/json"
	"testing"
	"time"

	coreknowledge "wefthq.dev/weft/core/knowledge"
)

// Moved from internal/model/model_test.go when the host
// Decision/Knowledge alias entries were deleted from internal/model/aliases.go.
// Plugin internal/model is the canonical home for the Decision entity and the
// knowledge graph envelope types; these guard tests cohabitate with the
// canonical struct + constant declarations in knowledge.go.

// ---------- Knowledge Validation Functions ----------

func TestValidDecidedBy(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"human", true},
		{"agent", true},
		{"recipe-owner", false},
		{"Human", false},
		{"", false},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			if got := ValidDecidedBy(tc.input); got != tc.want {
				t.Errorf("ValidDecidedBy(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

func TestValidDecisionStatus(t *testing.T) {
	valid := []string{"proposed", "approved", "implemented", "rejected", "superseded"}
	invalid := []string{"", "pending", "Proposed"}

	for _, v := range valid {
		if !ValidDecisionStatus(v) {
			t.Errorf("ValidDecisionStatus(%q) = false, want true", v)
		}
	}
	for _, v := range invalid {
		if ValidDecisionStatus(v) {
			t.Errorf("ValidDecisionStatus(%q) = true, want false", v)
		}
	}
}

func TestValidRelationType(t *testing.T) {
	valid := []string{"supersedes", "conflicts_with", "influences", "parent_child", "related"}
	invalid := []string{"", "blocks", "Supersedes"}

	for _, v := range valid {
		if !ValidRelationType(v) {
			t.Errorf("ValidRelationType(%q) = false, want true", v)
		}
	}
	for _, v := range invalid {
		if ValidRelationType(v) {
			t.Errorf("ValidRelationType(%q) = true, want false", v)
		}
	}
}

// ---------- All* listing helpers ----------

func TestAllDecisionStatuses(t *testing.T) {
	got := AllDecisionStatuses()
	want := []string{"proposed", "approved", "implemented", "rejected", "superseded"}
	assertStringSlice(t, "AllDecisionStatuses", got, want)
}

func TestAllRelationTypes(t *testing.T) {
	got := AllRelationTypes()
	want := []string{"supersedes", "conflicts_with", "influences", "parent_child", "related"}
	assertStringSlice(t, "AllRelationTypes", got, want)
}

func assertStringSlice(t *testing.T, name string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s returned %d items, want %d", name, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s[%d] = %q, want %q", name, i, got[i], want[i])
		}
	}
}

// ---------- Decision JSON ----------

func TestDecision_JSONRoundTrip(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	original := Decision{
		ID:           "dec1234567890abc",
		ProjectID:    "proj123456789abc",
		Title:        "Use JWT",
		Description:  "Use JWT for auth",
		DecisionType: DecisionTypeArchitectural,
		Status:       DecisionStatusApproved,
		Rationale:    "Industry standard",
		Alternatives: []string{"sessions", "API keys"},
		DecidedBy:    DecidedByHuman,
		ImpactLevel:  "high",
		Confidence:   0.95,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded Decision
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if decoded.DecisionType != original.DecisionType {
		t.Errorf("DecisionType = %q, want %q", decoded.DecisionType, original.DecisionType)
	}
	if decoded.ImpactLevel != "high" {
		t.Errorf("ImpactLevel = %q", decoded.ImpactLevel)
	}
	if len(decoded.Alternatives) != 2 {
		t.Fatalf("Alternatives length = %d, want 2", len(decoded.Alternatives))
	}
	if decoded.Alternatives[0] != "sessions" || decoded.Alternatives[1] != "API keys" {
		t.Errorf("Alternatives = %v", decoded.Alternatives)
	}
}

// ---------- Knowledge constants ----------

func TestKnowledgeRelationConstants(t *testing.T) {
	if RelationTypeSupersedes != "supersedes" {
		t.Errorf("RelationTypeSupersedes = %q", RelationTypeSupersedes)
	}
	if RelationTypeConflictsWith != "conflicts_with" {
		t.Errorf("RelationTypeConflictsWith = %q", RelationTypeConflictsWith)
	}
	if RelationTypeInfluences != "influences" {
		t.Errorf("RelationTypeInfluences = %q", RelationTypeInfluences)
	}
	if RelationTypeParentChild != "parent_child" {
		t.Errorf("RelationTypeParentChild = %q", RelationTypeParentChild)
	}
	if RelationTypeRelated != "related" {
		t.Errorf("RelationTypeRelated = %q", RelationTypeRelated)
	}
}

func TestDecidedByConstants(t *testing.T) {
	if DecidedByHuman != "human" {
		t.Errorf("DecidedByHuman = %q", DecidedByHuman)
	}
	if DecidedByAgent != "agent" {
		t.Errorf("DecidedByAgent = %q", DecidedByAgent)
	}
}

func TestDecisionStatusConstants(t *testing.T) {
	if DecisionStatusProposed != "proposed" {
		t.Errorf("DecisionStatusProposed = %q", DecisionStatusProposed)
	}
	if DecisionStatusApproved != "approved" {
		t.Errorf("DecisionStatusApproved = %q", DecisionStatusApproved)
	}
	if DecisionStatusImplemented != "implemented" {
		t.Errorf("DecisionStatusImplemented = %q", DecisionStatusImplemented)
	}
	if DecisionStatusRejected != "rejected" {
		t.Errorf("DecisionStatusRejected = %q", DecisionStatusRejected)
	}
	if DecisionStatusSuperseded != "superseded" {
		t.Errorf("DecisionStatusSuperseded = %q", DecisionStatusSuperseded)
	}
}

func TestKnowledgeConstantsAliasCore(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"RelationTypeSupersedes", RelationTypeSupersedes, coreknowledge.RelationSupersedes},
		{"RelationTypeConflictsWith", RelationTypeConflictsWith, coreknowledge.RelationConflictsWith},
		{"RelationTypeInfluences", RelationTypeInfluences, coreknowledge.RelationInfluences},
		{"RelationTypeParentChild", RelationTypeParentChild, coreknowledge.RelationParentChild},
		{"RelationTypeRelated", RelationTypeRelated, coreknowledge.RelationRelated},
		{"DecisionStatusProposed", DecisionStatusProposed, coreknowledge.StatusProposed},
		{"DecisionStatusApproved", DecisionStatusApproved, coreknowledge.StatusApproved},
		{"DecisionStatusImplemented", DecisionStatusImplemented, coreknowledge.StatusImplemented},
		{"DecisionStatusRejected", DecisionStatusRejected, coreknowledge.StatusRejected},
		{"DecisionStatusSuperseded", DecisionStatusSuperseded, coreknowledge.StatusSuperseded},
		{"DecidedByHuman", DecidedByHuman, coreknowledge.SourceHuman},
		{"DecidedByAgent", DecidedByAgent, coreknowledge.SourceAgent},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s = %q, want core/knowledge %q", tc.name, tc.got, tc.want)
			}
		})
	}
}
