package runtimegates

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReviewTruncateNoChangeTextSmallLimit(t *testing.T) {
	text := strings.Repeat("界", 64)
	for _, limit := range []int{1, len(noChangeTruncated) - 1} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("limit %d panicked: %v", limit, r)
				}
			}()
			got := truncateNoChangeText(text, limit)
			if len(got) > limit {
				t.Fatalf("limit %d exceeded: %q (%d bytes)", limit, got, len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("limit %d produced invalid UTF-8: %q", limit, got)
			}
		}()
	}
}
