package design

import (
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// CHARACTERIZATION: KB decision e12842f6-ba9b-4e65-8995-c5beebaea5c9 widens
// IsBlockingDesignFinding to veto CRITICAL findings in Completeness,
// Security/Compliance, or ESCALATE/HUMAN_DECISION action classes while keeping
// the severity gate CRITICAL-only. Severity normalization comes from
// internal/review and category matching is case-insensitive.
// runtimegates.hasBlocking still shares IsBlockingSeverity mechanics;
// release_shipped keeps
// its distinct WARNING+INFO-advisory policy through NormalizeSeverity.
func TestCharacterization_IsBlockingDesignFindingMatrix(t *testing.T) {
	tests := []struct {
		name        string
		severity    string
		category    string
		actionClass string
		wantBlocks  bool
	}{
		{name: "critical_completeness_blocks", severity: "CRITICAL", category: "Completeness", wantBlocks: true},
		{name: "high_completeness_does_not_block", severity: "HIGH", category: "Completeness", wantBlocks: false},
		{name: "medium_completeness_does_not_block", severity: "MEDIUM", category: "Completeness", wantBlocks: false},
		{name: "low_completeness_does_not_block", severity: "LOW", category: "Completeness", wantBlocks: false},
		{name: "info_completeness_does_not_block", severity: "INFO", category: "Completeness", wantBlocks: false},
		{name: "lowercase_critical_completeness_blocks", severity: "critical", category: "Completeness", wantBlocks: true},
		{name: "lowercase_info_completeness_does_not_block", severity: "info", category: "Completeness", wantBlocks: false},
		{name: "padded_critical_completeness_blocks", severity: " CRITICAL ", category: "Completeness", wantBlocks: true},
		{name: "padded_info_completeness_does_not_block", severity: " INFO ", category: "Completeness", wantBlocks: false},
		{name: "trailing_space_info_completeness_does_not_block", severity: "info ", category: "Completeness", wantBlocks: false},
		{name: "critical_lowercase_category_blocks", severity: "CRITICAL", category: "completeness", wantBlocks: true},
		{name: "critical_uppercase_category_blocks", severity: "CRITICAL", category: "COMPLETENESS", wantBlocks: true},
		{name: "critical_padded_category_blocks", severity: "CRITICAL", category: " Completeness ", wantBlocks: true},
		{name: "critical_depth_does_not_block", severity: "CRITICAL", category: "Depth", wantBlocks: false},
		{name: "critical_security_blocks", severity: "CRITICAL", category: "Security", wantBlocks: true},
		{name: "critical_security_compliance_blocks", severity: "CRITICAL", category: "Security/Compliance", wantBlocks: true},
		{name: "critical_escalate_blocks", severity: "CRITICAL", category: "Depth", actionClass: "ESCALATE", wantBlocks: true},
		{name: "critical_human_decision_blocks", severity: "CRITICAL", category: "Depth", actionClass: "HUMAN_DECISION", wantBlocks: true},
		{name: "critical_depth_autofix_does_not_block", severity: "CRITICAL", category: "Depth", actionClass: "AUTO_FIX", wantBlocks: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsBlockingDesignFinding(gate.Finding{
				Severity:    tc.severity,
				Category:    tc.category,
				ActionClass: tc.actionClass,
			})
			if got != tc.wantBlocks {
				t.Fatalf("IsBlockingDesignFinding(severity=%q, category=%q, actionClass=%q) = %v, want %v",
					tc.severity, tc.category, tc.actionClass, got, tc.wantBlocks)
			}
		})
	}
}

func TestCharacterization_IsBlockingDesignFindingHighDiffersFromProvenance(t *testing.T) {
	// Current divergence: review.IsBlockingFinding("HIGH", "") blocks on bare
	// severity, while design-specific blocking requires CRITICAL Completeness.
	got := IsBlockingDesignFinding(gate.Finding{Severity: "HIGH", Category: "Completeness"})
	if got {
		t.Fatalf("IsBlockingDesignFinding(HIGH Completeness) = true, want false")
	}
}
