package main

import (
	"sort"
	"strings"
)

func forbiddenTerm(text string, forbidden map[string]string, includeIdentifierNormalized bool) (string, string, bool) {
	candidates := semanticTermCandidates(text, includeIdentifierNormalized)
	terms := make([]string, 0, len(forbidden))
	for term := range forbidden {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	for _, term := range terms {
		reason := forbidden[term]
		for _, candidate := range candidates {
			if containsSemanticTerm(candidate, term) {
				return term, reason, true
			}
		}
	}
	return "", "", false
}

func semanticTermCandidates(text string, includeIdentifierNormalized bool) []string {
	lower := strings.ToLower(strings.ReplaceAll(text, "`", ""))
	if !includeIdentifierNormalized {
		return []string{lower}
	}
	normalized := normalizeSemanticIdentifierText(text)
	if normalized == lower {
		return []string{lower}
	}
	return []string{lower, normalized}
}

func normalizeSemanticIdentifierText(text string) string {
	cleaned := strings.ReplaceAll(text, "`", "")
	runes := []rune(cleaned)
	var b strings.Builder
	for i, r := range runes {
		if isASCIIUpper(r) {
			if shouldInsertSemanticUnderscore(runes, i) {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(toASCIILower(r))
	}
	return b.String()
}

func shouldInsertSemanticUnderscore(runes []rune, i int) bool {
	if i == 0 {
		return false
	}
	prev := runes[i-1]
	if !isSemanticIdentifierChar(prev) || prev == '_' {
		return false
	}
	if isASCIILower(prev) || isASCIIDigit(prev) {
		return true
	}
	if isASCIIUpper(prev) && i+1 < len(runes) && isASCIILower(runes[i+1]) {
		return true
	}
	return false
}

func containsSemanticTerm(text, term string) bool {
	start := 0
	for {
		idx := strings.Index(text[start:], term)
		if idx < 0 {
			return false
		}
		idx += start
		beforeOK := idx == 0 || !isSemanticWordChar(text[idx-1])
		after := idx + len(term)
		afterOK := after == len(text) || !isSemanticWordChar(text[after])
		if beforeOK && afterOK {
			return true
		}
		start = idx + 1
	}
}

func isSemanticWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
}

func isSemanticIdentifierChar(r rune) bool {
	return isASCIIUpper(r) || isASCIILower(r) || isASCIIDigit(r) || r == '_'
}

func isASCIIUpper(r rune) bool {
	return r >= 'A' && r <= 'Z'
}

func isASCIILower(r rune) bool {
	return r >= 'a' && r <= 'z'
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func toASCIILower(r rune) rune {
	if isASCIIUpper(r) {
		return r + ('a' - 'A')
	}
	return r
}
