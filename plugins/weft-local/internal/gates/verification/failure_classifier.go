package verification

import "strings"

// classifyFailures splits test failures into environment-related (sandbox,
// network, permissions) and code-related (real bugs). Returns counts of each.
//
// Complexity: O(N + M·k) where N is the line count, M is the number of failed
// tests, and k is the average size of a test's RUN/FAIL frame plus any
// out-of-frame goroutine lines that name the test. The previous implementation
// re-walked the entire log for every failed test (O(N·M)); we now build a
// per-test line-range index in a single pass and reuse it for classification.
// See the benchmark BenchmarkClassifyFailures_LargeLog for the regression
// envelope.
func classifyFailures(output string) (envCount, codeCount int) {
	lines := strings.Split(output, "\n")
	idx := indexTestBoundaries(lines)

	for _, fail := range idx.fails {
		if fail.testName != "" && testContextMatchesEnvIndexed(lines, idx, fail) {
			envCount++
		} else {
			codeCount++
		}
	}
	return
}

// testContextMatchesEnvIndexed is the index-aware replacement for the
// legacy per-test re-walk that classifyFailures used to do. It only walks
// lines belonging to one of `fail.testName`'s RUN frames plus the small
// set of out-of-frame panic/_test.go lines that mention the test by
// token. The caller passes the failing test's own testFailRef so we
// inspect that exact `--- FAIL:` line directly instead of re-scanning
// idx.fails (eliminating the redundant O(M) scan).
//
// Semantics mirror the legacy walker:
//   - In-frame `panic:` (after trim) lines matching an env signature → env.
//   - In-frame `..._test.go:...` lines matching an env signature → env.
//   - The closing `--- FAIL: <testName>` line itself can carry context; we
//     also check it.
//   - Out-of-frame panic/_test.go lines that name the test as a standalone
//     token AND match an env signature → env.
func testContextMatchesEnvIndexed(lines []string, idx testLineIndex, fail testFailRef) bool {
	testName := fail.testName
	if testName == "" {
		return false
	}

	// 1. Walk only this test's frame line ranges.
	for _, span := range idx.testRanges[testName] {
		for i := span[0]; i < span[1] && i < len(lines); i++ {
			trimmed := strings.TrimSpace(lines[i])
			if strings.HasPrefix(trimmed, "panic:") && matchesAnySignature(trimmed) {
				return true
			}
			if strings.Contains(trimmed, "_test.go:") && matchesAnySignature(trimmed) {
				return true
			}
		}
	}

	// 2. The matching `--- FAIL: <testName>` line itself can carry inline
	// context (a runner-printed panic recovered after the test name).
	if fail.lineIdx >= 0 && fail.lineIdx < len(lines) && matchesAnySignature(lines[fail.lineIdx]) {
		return true
	}

	// 3. Out-of-frame panic / _test.go lines that name this test.
	for _, lineIdx := range idx.outOfFrameLines {
		trimmed := strings.TrimSpace(lines[lineIdx])
		if !lineMentionsTest(trimmed, testName) {
			continue
		}
		if strings.HasPrefix(trimmed, "panic:") && matchesAnySignature(trimmed) {
			return true
		}
		if strings.Contains(trimmed, "_test.go:") && matchesAnySignature(trimmed) {
			return true
		}
	}

	return false
}
