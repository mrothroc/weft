package mcp

import (
	"testing"
)

func TestValidateLabel(t *testing.T) {
	valid := []string{
		"team:backend",
		"risk:high",
		"env:prod-us-east-1",
	}
	for _, l := range valid {
		if err := ValidateLabel(l); err != nil {
			t.Errorf("expected %q to be valid, got error: %v", l, err)
		}
	}

	invalid := []struct {
		label string
		desc  string
	}{
		{"no-colon", "missing colon"},
		{"empty-value:", "empty value"},
		{":no-namespace", "empty namespace"},
		{"", "empty string"},
		{"UPPER:case", "uppercase namespace"},
		{"special!:chars", "special chars in namespace"},
	}
	for _, tc := range invalid {
		if err := ValidateLabel(tc.label); err == nil {
			t.Errorf("expected %q (%s) to be invalid, got nil", tc.label, tc.desc)
		}
	}
}

func TestParseLabels(t *testing.T) {
	labels, err := ParseLabels("team:backend,risk:high")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(labels) != 2 {
		t.Fatalf("expected 2 labels, got %d", len(labels))
	}
	if labels[0] != "team:backend" || labels[1] != "risk:high" {
		t.Errorf("unexpected labels: %v", labels)
	}

	// Empty string returns nil.
	labels, err = ParseLabels("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if labels != nil {
		t.Errorf("expected nil, got %v", labels)
	}

	// Invalid label in list.
	_, err = ParseLabels("team:backend,INVALID")
	if err == nil {
		t.Error("expected error for invalid label in list")
	}
}
