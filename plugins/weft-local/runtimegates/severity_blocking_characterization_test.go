package runtimegates

import (
	"testing"

	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// CHARACTERIZATION: the R3 E3 design-section adjudication (PR #616) resolved the
// accidental padded/lowercase INFO drift in runtime gate mechanics.
// hasBlocking now routes through internalreview.IsBlockingSeverity;
// allInfoSeverity already did. release_shipped keeps a distinct
// WARNING+INFO-advisory policy with normalized mechanics, and design keeps the
// CRITICAL+Completeness veto with case-insensitive category matching.
func TestCharacterization_AllInfoSeverityMatrix(t *testing.T) {
	tests := []struct {
		name string
		in   []internalreview.Finding
		want bool
	}{
		{name: "empty_slice_is_true", in: nil, want: true},
		{name: "info_is_true", in: []internalreview.Finding{{Severity: "INFO"}}, want: true},
		{name: "lowercase_info_is_true", in: []internalreview.Finding{{Severity: "info"}}, want: true},
		{name: "padded_info_is_true", in: []internalreview.Finding{{Severity: " INFO "}}, want: true},
		{name: "trailing_space_info_is_true", in: []internalreview.Finding{{Severity: "info "}}, want: true},
		{name: "critical_is_false", in: []internalreview.Finding{{Severity: "CRITICAL"}}, want: false},
		{name: "high_is_false", in: []internalreview.Finding{{Severity: "HIGH"}}, want: false},
		{name: "medium_is_false", in: []internalreview.Finding{{Severity: "MEDIUM"}}, want: false},
		{name: "low_is_false", in: []internalreview.Finding{{Severity: "LOW"}}, want: false},
		{name: "mixed_info_and_low_is_false", in: []internalreview.Finding{{Severity: "INFO"}, {Severity: "LOW"}}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := allInfoSeverity(tc.in)
			if got != tc.want {
				t.Fatalf("allInfoSeverity(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestCharacterization_HasBlockingMatrix(t *testing.T) {
	tests := []struct {
		name string
		in   []review.Finding
		want bool
	}{
		{name: "empty_slice_is_false", in: nil, want: false},
		{name: "info_is_non_blocking", in: []review.Finding{{Severity: "INFO"}}, want: false},
		{name: "lowercase_info_is_non_blocking", in: []review.Finding{{Severity: "info"}}, want: false},
		{name: "padded_info_is_non_blocking", in: []review.Finding{{Severity: " INFO "}}, want: false},
		{name: "trailing_space_info_is_non_blocking", in: []review.Finding{{Severity: "info "}}, want: false},
		{name: "empty_severity_blocks", in: []review.Finding{{Severity: ""}}, want: true},
		{name: "critical_blocks", in: []review.Finding{{Severity: "CRITICAL"}}, want: true},
		{name: "high_blocks", in: []review.Finding{{Severity: "HIGH"}}, want: true},
		{name: "medium_blocks", in: []review.Finding{{Severity: "MEDIUM"}}, want: true},
		{name: "low_blocks", in: []review.Finding{{Severity: "LOW"}}, want: true},
		{name: "mixed_info_and_low_blocks", in: []review.Finding{{Severity: "INFO"}, {Severity: "LOW"}}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := hasBlocking(tc.in)
			if got != tc.want {
				t.Fatalf("hasBlocking(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestCharacterization_RuntimeGatePaddedInfoParity(t *testing.T) {
	if !allInfoSeverity([]internalreview.Finding{{Severity: " INFO "}}) {
		t.Fatalf("allInfoSeverity(padded INFO) = false, want true")
	}
	if hasBlocking([]review.Finding{{Severity: " INFO "}}) {
		t.Fatalf("hasBlocking(padded INFO) = true, want false")
	}
}
