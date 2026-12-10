package inputvalidator

import "regexp"

// fencedCodeBlockPattern matches a Markdown fenced code block, including the
// optional info string (language tag). Both ``` and ~~~ fences are supported.
// The pattern is non-greedy and tolerates internal blank lines.
var fencedCodeBlockPattern = regexp.MustCompile("(?s)(```[^\n]*\n.*?\n```|~~~[^\n]*\n.*?\n~~~)")

// buildProtectedRanges returns the byte ranges inside fenced code blocks in
// s. Ranges are inclusive of the fence delimiters so that a framing token
// landing on the closing fence line is still treated as protected.
func buildProtectedRanges(s string) [][2]int {
	matches := fencedCodeBlockPattern.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return nil
	}
	ranges := make([][2]int, 0, len(matches))
	for _, m := range matches {
		ranges = append(ranges, [2]int{m[0], m[1]})
	}
	return ranges
}

// isInsideRanges reports whether pos lies inside any of the given byte
// ranges (half-open [start, end)).
func isInsideRanges(pos int, ranges [][2]int) bool {
	for _, r := range ranges {
		if pos >= r[0] && pos < r[1] {
			return true
		}
	}
	return false
}
