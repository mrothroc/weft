package review

import "testing"

func TestNormalizeSeverity(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "whitespace", in: " INFO ", want: "INFO"},
		{name: "lowercase", in: "critical", want: "CRITICAL"},
		{name: "empty", in: "", want: ""},
		{name: "tabs_newlines", in: "\thigh\n", want: "HIGH"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeSeverity(tc.in); got != tc.want {
				t.Fatalf("NormalizeSeverity(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsBlockingSeverity(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "info", in: "INFO", want: false},
		{name: "lowercase_info", in: "info", want: false},
		{name: "padded_info", in: " INFO ", want: false},
		{name: "trailing_space_info", in: "info ", want: false},
		{name: "low_blocks", in: "LOW", want: true},
		{name: "medium_blocks", in: "MEDIUM", want: true},
		{name: "high_blocks", in: "HIGH", want: true},
		{name: "critical_blocks", in: "CRITICAL", want: true},
		{name: "lowercase_critical_blocks", in: "critical", want: true},
		{name: "padded_high_blocks", in: " HIGH ", want: true},
		{name: "empty_blocks", in: "", want: true},
		{name: "bogus_blocks", in: "BOGUS", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsBlockingSeverity(tc.in); got != tc.want {
				t.Fatalf("IsBlockingSeverity(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestIsBlockingFinding_Matrix covers the (severity, action_class) decision
// table that previously lived in internal/provenance. The plugin review
// package now owns this matrix so callers cannot drift on "what blocks".
func TestIsBlockingFinding_Matrix(t *testing.T) {
	cases := []struct {
		name        string
		severity    string
		actionClass string
		want        bool
	}{
		// action_class promotes any severity to blocking.
		{"escalate_overrides_low_severity", "LOW", "ESCALATE", true},
		{"escalate_overrides_info_severity", "INFO", "ESCALATE", true},
		{"escalate_overrides_empty_severity", "", "ESCALATE", true},
		{"human_decision_overrides_low_severity", "LOW", "HUMAN_DECISION", true},
		{"human_decision_overrides_medium", "MEDIUM", "HUMAN_DECISION", true},
		// Severity blocks even when action_class is the default ADVISORY/empty.
		{"critical_blocks_with_empty_action", "CRITICAL", "", true},
		{"high_blocks_with_empty_action", "HIGH", "", true},
		{"critical_blocks_with_advisory_action", "CRITICAL", "ADVISORY", true},
		{"high_blocks_with_advisory_action", "HIGH", "ADVISORY", true},
		// Non-blocking severities pass through.
		{"medium_is_advisory", "MEDIUM", "", false},
		{"warning_is_advisory", "WARNING", "", false},
		{"low_is_advisory", "LOW", "", false},
		{"info_is_advisory", "INFO", "", false},
		{"empty_is_advisory", "", "", false},
		// Normalization: trimming + case-insensitivity must apply.
		{"trimmed_critical_blocks", "  CRITICAL  ", "", true},
		{"lower_case_critical_blocks", "critical", "", true},
		{"lower_case_escalate_blocks", "low", "escalate", true},
		{"mixed_case_human_decision_blocks", "", "Human_Decision", true},
		{"trimmed_high_blocks", "\thigh\n", "", true},
		// Garbage / unknown values fall through to advisory.
		{"unknown_severity_is_advisory", "BLOCKER", "", false},
		{"unknown_action_is_advisory", "MEDIUM", "IGNORE", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsBlockingFinding(tc.severity, tc.actionClass); got != tc.want {
				t.Errorf("IsBlockingFinding(severity=%q, actionClass=%q) = %v, want %v",
					tc.severity, tc.actionClass, got, tc.want)
			}
		})
	}
}
