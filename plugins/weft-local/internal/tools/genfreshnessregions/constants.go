package main

import (
	"sort"
	"strings"

	"wefthq.dev/weft/internal/freshness"
)

// staleBinaryConstantsSection renders the stale-binary-constants region from the
// vocabulary package itself.
//
// Before this read internal/freshness, the generator AST-parsed internal/mcp and
// cross-checked the reason codes it found at emission sites against the case
// labels of stalenessRemedy. That cross-check is now subsumed twice over: the
// vocabulary declares each code exactly once, and the consumers are proven
// exhaustive against it by tests in those consumers. A generator that parses
// source cannot see a code that is never emitted, and a cross-check between two
// hand-maintained lists can only tell you that they disagree, not which is
// right. Reading AllStates/AllReasons removes the second list entirely.
//
// The region keeps its original two categories, freshness_state then reason_code,
// so the rendered bytes are unchanged from the AST-parsing generator. The other
// vocabulary enumerators (AllModes, AllCurrencyScopes) are values on the same
// envelope and are pinned by internal/freshness's vocabulary test and guarded by
// lint-freshness-vocab, but they are deliberately not added to this table here:
// this region's width is not what the task changed.
//
// Each list comes from an enumerator, so a new vocabulary value appears here
// without an edit to this file, and make verify-generated fails until the
// committed doc matches.
func staleBinaryConstantsSection() (string, error) {
	states := freshness.AllStates()
	reasons := freshness.AllReasons()

	// Fail closed: an empty enumerator would silently emit a table that omits a
	// whole category, which verify-generated would happily accept as the new
	// committed state.
	if len(states) == 0 {
		return "", errEmptyEnumerator("freshness.AllStates")
	}
	if len(reasons) == 0 {
		return "", errEmptyEnumerator("freshness.AllReasons")
	}

	var b strings.Builder
	b.WriteString("| Category | Value |\n")
	b.WriteString("|---|---|\n")
	writeRows(&b, "freshness_state", toStrings(states))
	writeRows(&b, "reason_code", toStrings(reasons))
	return b.String(), nil
}

func writeRows(b *strings.Builder, category string, values []string) {
	for _, v := range values {
		b.WriteString("| " + category + " | `" + v + "` |\n")
	}
}

// toStrings renders any string-kinded enumerator as []string. It copies, so a
// caller mutating the result cannot affect the vocabulary package.
func toStrings[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	return out
}

// sortedUnique returns a sorted, deduplicated copy of the input. The CI-trigger
// region uses it to normalize parsed workflow branch names.
func sortedUnique(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	sort.Strings(s)
	u := make([]string, 0, len(s))
	for _, v := range s {
		if len(u) == 0 || u[len(u)-1] != v {
			u = append(u, v)
		}
	}
	return u
}

type emptyEnumeratorError struct{ name string }

func (e emptyEnumeratorError) Error() string {
	return e.name + " returned an empty vocabulary list; the generated region would omit a whole category"
}

func errEmptyEnumerator(name string) error { return emptyEnumeratorError{name: name} }
