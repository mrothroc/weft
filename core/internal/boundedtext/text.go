// Package boundedtext normalizes text for bounded, single-line diagnostics.
package boundedtext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Normalize returns sanitized text and whether it was truncated. The byte limit
// includes the "..." suffix and must be at least three.
func Normalize(value string, limit int) (string, bool) {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(value, "?"))
	if len(value) <= limit {
		return value, false
	}
	value = value[:limit-3]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value + "...", true
}
