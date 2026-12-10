package runtimeexecutor

import (
	"regexp"
	"strconv"
)

// acceptanceOrdinal matches a numbered-list ordinal the way weft actually writes
// acceptance criteria: a run of 1-3 digits followed by "." or ")", standing at a
// token boundary (the start of the text, or just after whitespace or an opening
// punctuation character) and followed by whitespace.
//
// The boundary requirement is what keeps version numbers and decimals out:
// "v1.2" and "0.5 s" and "section 3.4" have no boundary before the digits run
// the way the regex needs, or no whitespace after the closing punctuation.
var acceptanceOrdinal = regexp.MustCompile(`(?:^|[\s([{"'*_-])(\d{1,3})[.)]\s`)

// countAcceptanceItems returns the length of the LONGEST run of ascending
// ordinals 1, 2, 3, … in ac, where each k appears after k-1.
//
// It intentionally measures a length, not a convention: an inline list
// ("1. foo 2. bar" on one line) and a line-start list both count, a stray "2."
// with no preceding "1." does not, and a later restart of the numbering counts
// from its own "1.". Empty input, or any input with no such run, yields 0.
//
// This is deliberately tolerant. ADR 0016 governs this area: weft must not
// invent an AC key space or require an authoring convention, so this counts what
// the corpus actually contains and never rejects text for its shape.
func countAcceptanceItems(ac string) int {
	best, current := 0, 0
	for _, m := range acceptanceOrdinal.FindAllStringSubmatch(ac, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		switch n {
		case current + 1:
			current++
		case 1:
			current = 1
		default:
			current = 0
		}
		if current > best {
			best = current
		}
	}
	return best
}

// acItemsComplexity maps a numbered-AC-item count to routing complexity points:
// 1 point per 3 items, capped at 2. The weight lives here and nowhere else.
//
// The rate is deliberately below the router's original verification-step rate
// (1 per 2, capped at 3). That term never fired on real acceptance criteria, so
// the tier thresholds were never calibrated against it; measured on a sample of
// real tasks, the original rate would have moved most tasks up a cost tier,
// while this rate moves roughly a third and puts few into the high tier.
func acItemsComplexity(n int) int {
	if n <= 0 {
		return 0
	}
	points := n / 3
	if points > 2 {
		points = 2
	}
	return points
}
