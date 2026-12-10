package boundedtext

import (
	"testing"
	"unicode/utf8"
)

func TestNormalize(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		limit       int
		want        string
		truncated   bool
	}{
		{"empty", "", 8, "", false},
		{"below_limit", "abcdefg", 8, "abcdefg", false},
		{"at_limit", "abcdefgh", 8, "abcdefgh", false},
		{"above_limit", "abcdefghi", 8, "abcde...", true},
		{"minimum_limit", "abcd", 3, "...", true},
		{"rune_at_limit", "abcde界", 8, "abcde界", false},
		{"rune_before_cut", "ab界wxyz", 8, "ab界...", true},
		{"rune_across_cut", "abc界xyz", 8, "abc...", true},
		{"four_byte_rune_across_cut", "ab🌱xyz", 8, "ab...", true},
		{"invalid_utf8", "a\xff\xfez\xff", 8, "a?z?", false},
		{"invalid_utf8_before_limit", "abcdef\xff\xfe", 8, "abcdef?", false},
		{"invalid_utf8_truncated", "abcd\xff\xfeghij", 8, "abcd?...", true},
		{"controls", "a\n\t\x00\u0085z", 8, "a    z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, truncated := Normalize(tc.input, tc.limit)
			if got != tc.want || truncated != tc.truncated || !utf8.ValidString(got) || len(got) > tc.limit {
				t.Fatalf("Normalize(%q, %d) = (%q, %v), want (%q, %v)", tc.input, tc.limit, got, truncated, tc.want, tc.truncated)
			}
		})
	}
}
