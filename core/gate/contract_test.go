package gate

import (
	"encoding/json"
	"testing"
)

func TestTypedContractJSONRoundTrip(t *testing.T) {
	original := TypedContract{
		Guarantees: map[string]Guarantee{
			"structural": {
				Type:           "structural",
				Description:    "All required files exist",
				GateFamilyName: "file-presence",
				Required:       true,
			},
			"behavioral": {
				Type:           "behavioral",
				Description:    "All tests pass",
				GateFamilyName: "test-runner",
				Required:       true,
			},
			"consistency": {
				Type:           "consistency",
				Description:    "No conflicting definitions",
				GateFamilyName: "lint-check",
				Required:       false,
			},
		},
		RevisionBudget: 3,
	}

	data, err := json.Marshal(&original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded TypedContract
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(decoded.Guarantees) != len(original.Guarantees) {
		t.Fatalf("guarantee count: got %d, want %d", len(decoded.Guarantees), len(original.Guarantees))
	}
	if decoded.RevisionBudget != original.RevisionBudget {
		t.Fatalf("revision budget: got %d, want %d", decoded.RevisionBudget, original.RevisionBudget)
	}

	for key, want := range original.Guarantees {
		got, ok := decoded.Guarantees[key]
		if !ok {
			t.Errorf("missing guarantee %q after round-trip", key)
			continue
		}
		if got.Type != want.Type {
			t.Errorf("guarantee %q type: got %q, want %q", key, got.Type, want.Type)
		}
		if got.Description != want.Description {
			t.Errorf("guarantee %q description: got %q, want %q", key, got.Description, want.Description)
		}
		if got.GateFamilyName != want.GateFamilyName {
			t.Errorf("guarantee %q gate family: got %q, want %q", key, got.GateFamilyName, want.GateFamilyName)
		}
		if got.Required != want.Required {
			t.Errorf("guarantee %q required: got %v, want %v", key, got.Required, want.Required)
		}
	}
}

func TestTypedContractValidateEmptyGuarantees(t *testing.T) {
	c := TypedContract{
		Guarantees:     map[string]Guarantee{},
		RevisionBudget: 1,
	}
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for empty guarantees, got nil")
	}

	c2 := TypedContract{
		Guarantees:     nil,
		RevisionBudget: 1,
	}
	if err := c2.Validate(); err == nil {
		t.Fatal("expected error for nil guarantees, got nil")
	}
}

func TestTypedContractValidateNegativeBudget(t *testing.T) {
	c := TypedContract{
		Guarantees: map[string]Guarantee{
			"structural": {
				Type:           "structural",
				Description:    "files exist",
				GateFamilyName: "file-check",
				Required:       true,
			},
		},
		RevisionBudget: -1,
	}
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for negative revision budget, got nil")
	}
}

func TestTypedContractValidateSuccess(t *testing.T) {
	c := TypedContract{
		Guarantees: map[string]Guarantee{
			"structural": {
				Type:           "structural",
				Description:    "files exist",
				GateFamilyName: "file-check",
				Required:       true,
			},
		},
		RevisionBudget: 0,
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("expected valid contract, got error: %v", err)
	}
}

func TestTypedContractValidateMissingFields(t *testing.T) {
	tests := []struct {
		name string
		g    Guarantee
	}{
		{"empty type", Guarantee{Type: "", GateFamilyName: "x"}},
		{"empty gate family", Guarantee{Type: "structural", GateFamilyName: ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := TypedContract{
				Guarantees:     map[string]Guarantee{"k": tt.g},
				RevisionBudget: 1,
			}
			if err := c.Validate(); err == nil {
				t.Fatal("expected validation error, got nil")
			}
		})
	}
}
