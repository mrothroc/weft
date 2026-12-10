// Package textutil holds small string helpers shared across gates.
package textutil

import "unicode/utf8"

// TruncateUTF8 returns the longest prefix of s that is at most limit bytes and
// ends on a rune boundary.
func TruncateUTF8(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
