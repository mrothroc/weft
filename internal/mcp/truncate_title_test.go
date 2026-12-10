package mcp

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestTruncateTitle_LengthNeverExceedsMaxLen pins the contract that the
// returned string is at most maxLen runes INCLUDING the appended ellipsis.
// This is the regression for the CL3 review LOW/CORRECTNESS finding: a prior
// shape appended a 3-rune "..." to maxLen-1 runes, overflowing to maxLen+2.
func TestTruncateTitle_LengthNeverExceedsMaxLen(t *testing.T) {
	const ellipsis = "…"
	long := strings.Repeat("a", 200)

	cases := []struct {
		name   string
		in     string
		maxLen int
	}{
		{"no truncation needed (shorter)", "short", 120},
		{"no truncation needed (exact)", strings.Repeat("b", 10), 10},
		{"truncated long", long, 120},
		{"truncated to small", long, 5},
		{"truncated to two (one rune plus ellipsis)", long, 2},
		{"truncated to one (ellipsis only)", long, 1},
		{"truncated to zero", long, 0},
		{"truncated to negative", long, -3},
		{"multibyte runes counted, not bytes", strings.Repeat("世", 200), 50},
		{"emoji runes counted, not bytes", strings.Repeat("🚀", 200), 50},
		{"emoji truncated to two", strings.Repeat("🚀", 200), 2},
		{"emoji truncated to one (ellipsis only)", strings.Repeat("🚀", 200), 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateTitle(tc.in, tc.maxLen)
			gotRunes := len([]rune(got))

			// The result is a truncated PREFIX of the input, so it must stay
			// valid UTF-8: a byte-based slice would cut a multibyte rune in
			// half and produce a replacement character.
			if !utf8.ValidString(got) {
				t.Fatalf("truncateTitle(%q, %d) = %q; result is not valid UTF-8", tc.in, tc.maxLen, got)
			}

			// Core invariant: when maxLen >= 0 the result must never
			// exceed maxLen runes (ellipsis included). For maxLen < 0 the
			// result is empty.
			limit := tc.maxLen
			if limit < 0 {
				limit = 0
			}
			if gotRunes > limit {
				t.Fatalf("truncateTitle(%q, %d) = %q (%d runes); exceeds maxLen %d",
					tc.in, tc.maxLen, got, gotRunes, tc.maxLen)
			}

			// When the input fit, it must be returned verbatim (no ellipsis).
			if len([]rune(tc.in)) <= tc.maxLen {
				if got != tc.in {
					t.Fatalf("truncateTitle(%q, %d) = %q; expected verbatim input", tc.in, tc.maxLen, got)
				}
				if strings.HasSuffix(got, ellipsis) {
					t.Fatalf("truncateTitle(%q, %d) = %q; unexpected ellipsis on non-truncated input", tc.in, tc.maxLen, got)
				}
				return
			}

			// When the input was truncated and there is room (maxLen >= 1),
			// the result must end with the single-rune ellipsis.
			if tc.maxLen >= 1 && !strings.HasSuffix(got, ellipsis) {
				t.Fatalf("truncateTitle(%q, %d) = %q; expected trailing ellipsis on truncation", tc.in, tc.maxLen, got)
			}
		})
	}
}
