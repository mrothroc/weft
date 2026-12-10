package acceptance

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestManagedIntervalDiffSummaryTruncatesOnRuneBoundary(t *testing.T) {
	out := strings.Repeat("a", maxDiffSummaryBytes-1) + "界" + "tail"
	got := truncateDiffSummary(out)
	if !utf8.ValidString(got) {
		t.Fatalf("truncation split a multi-byte rune: %q", got[len(got)-4:])
	}
	if len(got) > maxDiffSummaryBytes {
		t.Fatalf("truncation exceeded bound: %d", len(got))
	}
}
