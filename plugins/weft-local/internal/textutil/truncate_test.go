package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8(t *testing.T) {
	for _, tc := range []struct {
		name  string
		in    string
		limit int
		want  string
	}{
		{"exact_ascii", "hello", 5, "hello"},
		{"short_ascii", "hi", 5, "hi"},
		{"limit_zero", "hello", 0, ""},
		{"limit_negative", "hello", -3, ""},
		{"ascii_cut", "hello", 3, "hel"},
		{"rune_straddling_limit_dropped", "a\u754c", 2, "a"},
		{"rune_fits_exactly", "a\u754c", 4, "a\u754c"},
		{"all_multibyte", strings.Repeat("\u754c", 4), 5, "\u754c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TruncateUTF8(tc.in, tc.limit); got != tc.want {
				t.Fatalf("TruncateUTF8(%q, %d) = %q, want %q", tc.in, tc.limit, got, tc.want)
			}
		})
	}
}

func TestTruncateUTF8PreservesValidity(t *testing.T) {
	in := strings.Repeat("a\u754c", 100)
	for limit := 0; limit <= len(in); limit++ {
		got := TruncateUTF8(in, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("limit %d produced invalid UTF-8 %q", limit, got)
		}
		if len(got) > limit {
			t.Fatalf("limit %d exceeded by %d bytes", limit, len(got))
		}
	}
}
