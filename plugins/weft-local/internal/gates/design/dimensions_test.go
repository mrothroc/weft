package design

import (
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestIsBlockingDesignFinding(t *testing.T) {
	tests := []struct {
		name     string
		finding  gate.Finding
		expected bool
	}{
		{
			name:     "CRITICAL Completeness blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Completeness"},
			expected: true,
		},
		{
			name:     "lowercase critical Completeness blocks",
			finding:  gate.Finding{Severity: "critical", Category: "Completeness"},
			expected: true,
		},
		{
			name:     "padded CRITICAL Completeness blocks",
			finding:  gate.Finding{Severity: " CRITICAL ", Category: " Completeness "},
			expected: true,
		},
		{
			name:     "CRITICAL Depth does not block",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Depth"},
			expected: false,
		},
		{
			name:     "CRITICAL Security blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Security"},
			expected: true,
		},
		{
			name:     "CRITICAL Security/Compliance blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Security/Compliance"},
			expected: true,
		},
		{
			name:     "CRITICAL Security / Compliance blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Security / Compliance"},
			expected: true,
		},
		{
			name:     "CRITICAL Compliance blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Compliance"},
			expected: true,
		},
		{
			name:     "CRITICAL ESCALATE action class blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Depth", ActionClass: "ESCALATE"},
			expected: true,
		},
		{
			name:     "CRITICAL HUMAN_DECISION action class blocks",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Depth", ActionClass: "HUMAN_DECISION"},
			expected: true,
		},
		{
			name:     "CRITICAL Depth AUTO_FIX does not block",
			finding:  gate.Finding{Severity: "CRITICAL", Category: "Depth", ActionClass: "AUTO_FIX"},
			expected: false,
		},
		{
			name:     "HIGH Completeness does not block",
			finding:  gate.Finding{Severity: "HIGH", Category: "Completeness"},
			expected: false,
		},
		{
			name:     "HIGH Security does not block",
			finding:  gate.Finding{Severity: "HIGH", Category: "Security"},
			expected: false,
		},
		{
			name:     "MEDIUM Completeness does not block",
			finding:  gate.Finding{Severity: "MEDIUM", Category: "Completeness"},
			expected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsBlockingDesignFinding(tc.finding); got != tc.expected {
				t.Errorf("IsBlockingDesignFinding(%+v) = %v, want %v",
					tc.finding, got, tc.expected)
			}
		})
	}
}
