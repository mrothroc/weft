package verification

import "strings"

// testFailRef remembers one `--- FAIL:` line plus its parsed test name so
// classifyFailures does not have to re-scan the log to enumerate failures.
type testFailRef struct {
	testName string
	lineIdx  int
}

// testLineIndex is the per-line-walk-once data structure consumed by
// classifyFailures and testContextMatchesEnvIndexed. It captures:
//
//   - testRanges: for each test name, the [start, end) half-open line spans
//     that lie inside `=== RUN <testName>` / next-RUN-or-fail boundaries. A
//     test may have multiple spans if it is RUN repeatedly (parent + retry).
//   - fails: every `--- FAIL: <name>` line in source order, named.
//   - outOfFrameLines: the line indices that sit OUTSIDE any RUN frame and
//     start with `panic:` (after trim) or contain `_test.go:`. The legacy
//     unscoped fallback path scanned these for test-name mentions; we keep
//     that behavior but only walk the small candidate set instead of the
//     entire log per failed test.
type testLineIndex struct {
	testRanges      map[string][][2]int
	fails           []testFailRef
	outOfFrameLines []int
}

// openFrame is one open `=== RUN <name>` frame on the boundary stack.
// `start` is the first line BELONGING to the frame (i.e. the line after
// the RUN/FAIL boundary that opened it). The stack lets a parent test's
// frame re-open after each of its subtests' frames close — Go test prints
// `--- FAIL: TestParent` AFTER its subtests' FAIL lines, and any teardown
// output (recovered panic, cleanup error) between the subtest's FAIL and
// the parent's FAIL belongs to the parent.
type openFrame struct {
	name  string
	start int
}

// indexTestBoundaries walks the test log once and records the structural
// information classifyFailures needs to classify every failed test in
// O(N + M·k) instead of O(N·M).
//
// Frames are tracked on a stack so subtests nest inside parents correctly:
// `=== RUN TestParent/sub` pushes a new frame ON TOP of TestParent's
// frame (parent's current range is flushed first), and `--- FAIL:
// TestParent/sub` pops the subtest and re-opens the parent's frame at
// the next line so subsequent parent-level output is attributed to the
// parent rather than to no test. Pre-stack (carried over from the legacy
// walker), `=== RUN TestParent/sub` flushed and dropped the parent's
// frame outright, so parent-level output AFTER a subtest's FAIL fell
// out of every frame and was missed by per-test env classification.
func indexTestBoundaries(lines []string) testLineIndex {
	idx := testLineIndex{testRanges: make(map[string][][2]int)}

	// Stack of currently-open frames, deepest (innermost) last. Top of
	// stack is the frame whose lines are currently being collected.
	var stack []openFrame

	top := func() *openFrame {
		if len(stack) == 0 {
			return nil
		}
		return &stack[len(stack)-1]
	}

	// flushTop records the top frame's open range [top.start, endExclusive)
	// to testRanges. It does NOT pop — boundary handlers decide whether
	// to pop, re-open with a new start, or push a child on top.
	flushTop := func(endExclusive int) {
		t := top()
		if t == nil || t.start < 0 || endExclusive <= t.start {
			return
		}
		idx.testRanges[t.name] = append(idx.testRanges[t.name], [2]int{t.start, endExclusive})
	}

	// isSubtestOf reports whether `child` is a subtest of `parent` (e.g.
	// "TestParent/sub" is a subtest of "TestParent"). Go encodes
	// subtests as `Parent/<name>`, so a strict `<parent>/` prefix on the
	// child is the canonical test for nesting.
	isSubtestOf := func(child, parent string) bool {
		if parent == "" || len(child) <= len(parent)+1 {
			return false
		}
		return child[len(parent)] == '/' && child[:len(parent)] == parent
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)

		// A `=== RUN <name>` line opens a new frame. If <name> is a
		// subtest of the current top, push it on top of the parent
		// (parent's current range is flushed first; parent stays on
		// the stack and is re-opened when the subtest's FAIL pops).
		// If <name> is unrelated, unwind the stack down to a parent
		// of <name> (or empty), then push.
		if strings.Contains(line, "=== RUN") {
			name := extractRunTestName(line)
			// Flush the current top up to i (we always close the
			// existing range at this boundary line).
			flushTop(i)
			if name == "" {
				// Unparseable RUN line — close out the top frame
				// and continue. Don't pop the stack: a malformed
				// line shouldn't drop a real open frame.
				if t := top(); t != nil {
					t.start = -1
				}
				continue
			}
			// Unwind: pop any frames that are NOT ancestors of
			// `name`. A frame is an ancestor when `name` is a
			// subtest (or sub-subtest) of it. Top-level tests and
			// retries (same name as top) clear the stack entirely.
			for {
				t := top()
				if t == nil {
					break
				}
				if isSubtestOf(name, t.name) {
					break
				}
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, openFrame{name: name, start: i + 1})
			continue
		}

		// A `--- FAIL: <name>` line closes the matching open frame
		// and re-opens its parent (if any) for subsequent lines.
		if strings.Contains(line, "--- FAIL:") {
			flushTop(i)
			name := extractTestName(line)
			// Pop frames until we find one matching `name`. In
			// well-formed output the top IS `name`; defensively
			// pop spurious nested frames whose FAIL line was lost.
			for len(stack) > 0 && stack[len(stack)-1].name != name {
				stack = stack[:len(stack)-1]
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			// Re-open the parent's frame (if any) starting at the
			// next line so output between this FAIL and the next
			// boundary is attributed to the parent.
			if t := top(); t != nil {
				t.start = i + 1
			}
			idx.fails = append(idx.fails, testFailRef{testName: name, lineIdx: i})
			continue
		}

		// Inside an open frame: nothing to record here — the range
		// will be flushed at the next boundary. Outside any frame,
		// collect the line if it could matter for legacy panic /
		// _test.go attribution by test-name mention.
		if top() == nil && isOutOfFrameCandidate(trimmed) {
			idx.outOfFrameLines = append(idx.outOfFrameLines, i)
		}
	}

	// EOF closes any still-open frames.
	for len(stack) > 0 {
		flushTop(len(lines))
		stack = stack[:len(stack)-1]
	}

	return idx
}

// extractRunTestName mirrors runLineNamesTest's parsing but returns the
// name instead of comparing against a fixed string. Returns "" when the
// RUN line cannot be parsed.
func extractRunTestName(line string) string {
	idx := strings.Index(line, "=== RUN")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimLeft(line[idx+len("=== RUN"):], " \t")
	// Test name terminates at whitespace.
	end := len(rest)
	for i := 0; i < len(rest); i++ {
		if rest[i] == ' ' || rest[i] == '\t' {
			end = i
			break
		}
	}
	return rest[:end]
}

// extractTestName pulls the test name from a "--- FAIL: TestName (0.00s)" line.
func extractTestName(line string) string {
	idx := strings.Index(line, "--- FAIL: ")
	if idx < 0 {
		return ""
	}
	rest := line[idx+len("--- FAIL: "):]
	if sp := strings.IndexByte(rest, ' '); sp > 0 {
		return rest[:sp]
	}
	return strings.TrimSpace(rest)
}

// isOutOfFrameCandidate reports whether a line OUTSIDE any RUN frame is
// worth keeping for the panic/_test.go-mentions-test fallback path. Only
// these line shapes can possibly trigger the legacy attribution rule.
func isOutOfFrameCandidate(trimmed string) bool {
	if strings.HasPrefix(trimmed, "panic:") {
		return true
	}
	if strings.Contains(trimmed, "_test.go:") {
		return true
	}
	return false
}

// lineMentionsTest reports whether a line mentions `testName` as a
// standalone token (not as a prefix of a longer name). Used when
// attributing out-of-frame lines (e.g. panic goroutine headers) to a
// specific test.
func lineMentionsTest(line, testName string) bool {
	for {
		idx := strings.Index(line, testName)
		if idx < 0 {
			return false
		}
		// Char immediately before must be a non-identifier boundary
		// (start of string, whitespace, or punctuation).
		before := byte(' ')
		if idx > 0 {
			before = line[idx-1]
		}
		if !isIdentByte(before) {
			rest := line[idx+len(testName):]
			// Char immediately after must also be a non-identifier
			// boundary so e.g. `TestAuth` does not match `TestAuthToken`.
			if rest == "" || !isIdentByte(rest[0]) {
				return true
			}
		}
		// No match here; keep searching.
		line = line[idx+1:]
	}
}

// isIdentByte reports whether b is a Go-identifier byte (letters,
// digits, underscore). Test names are Go identifiers, so a boundary
// is any byte that is NOT an identifier byte.
func isIdentByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z':
		return true
	case b >= 'A' && b <= 'Z':
		return true
	case b >= '0' && b <= '9':
		return true
	case b == '_':
		return true
	}
	return false
}
