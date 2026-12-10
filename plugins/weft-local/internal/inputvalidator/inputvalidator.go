// Package inputvalidator strips literal MCP tool-call XML framing that
// occasionally bleeds into string parameters when an MCP client serialises a
// tool call with multiple string fields.
//
// # Background
//
// During an earlier investigation we discovered tasks
// whose acceptance_criteria field arrived empty even though the criteria text
// was visibly present in the originating tool call. Root cause: certain MCP
// clients (Claude Code, codex) constructed JSON-RPC payloads where the literal
// XML tags from the tool-call frame ended up embedded inside the preceding
// string parameter. A typical corrupted description looked like:
//
//	"description": "the real description ... </description>\n<parameter name=\"acceptance_criteria\">the AC text</parameter>"
//
// The downstream handler then stored the entire blob (including the framing
// tags and the would-be sibling field's contents) as `description`, while
// `acceptance_criteria` came through as the empty string the client actually
// sent for it. The bug is silent — the data looks plausible — and erodes
// tracker trust.
//
// # Behavior
//
// StripFraming detects the earliest framing token in the input and truncates
// everything from that token onward. Detected tokens:
//
//   - </description>, </acceptance_criteria>, </title>, </summary>, </notes>
//   - <parameter name="...">
//
// Content inside fenced Markdown code blocks (``` ... ``` or ```xml ... ```)
// is preserved verbatim, so a description that legitimately includes a
// fenced code sample of XML is not stripped.
//
// The function returns the cleaned string, a boolean indicating whether any
// framing was stripped, and the raw fragment that was removed (for callers
// that want to surface a hint to the agent).
//
// # Why strip rather than reject
//
// Rejecting would force the caller to re-serialise the tool call, but the
// caller cannot detect the bug client-side — the JSON they emit looks fine,
// the corruption happens in the harness that turned XML tool-call framing
// into JSON. Stripping plus a guidance hint keeps the OODA loop intact: the
// caller sees that something was trimmed, can re-issue the call with the
// intended sibling fields populated, and meanwhile the entity still gets
// stored without garbage in its long-form fields.
package inputvalidator

import (
	"regexp"
	"strings"
)

// CleanResult captures the outcome of validating a string input.
type CleanResult struct {
	// Cleaned is the input with any framing artefacts stripped.
	Cleaned string
	// Stripped is true when StripFraming removed framing from the input.
	Stripped bool
	// Removed is the verbatim fragment that was removed (everything from the
	// first framing token to the end of the input). Empty when Stripped is
	// false. Useful for surfacing a hint to the caller about which sibling
	// field probably should have received the trailing content.
	Removed string
	// Trigger is a short label naming the framing token that triggered the
	// strip (for example "</description>" or `<parameter name="acceptance_criteria">`).
	// Empty when Stripped is false.
	Trigger string
}

// closeTagPattern matches closing XML framing tags for the long-form string
// fields produced by the tasks/designs/releases/epics/journeys MCP tools. The
// list is intentionally narrow: it covers the fields known to bleed during
// MCP tool-call serialisation. New fields should be added here when they are
// discovered to suffer the same bug.
var closeTagPattern = regexp.MustCompile(`(?i)</(description|acceptance_criteria|title|summary|notes)>`)

// parameterTagPattern matches an opening MCP tool-call parameter tag, e.g.
//
//	<parameter name="acceptance_criteria">
//	<parameter name='title'>
//
// The attribute value is captured for diagnostic purposes.
var parameterTagPattern = regexp.MustCompile(`(?i)<parameter\s+name\s*=\s*["']([^"']+)["']\s*>`)

// StripFraming inspects s for embedded MCP tool-call XML framing and returns
// a CleanResult. Content inside fenced Markdown code blocks is preserved
// verbatim. If no framing is detected, the result echoes s unchanged with
// Stripped=false.
//
// Detection is single-pass: the first framing token found outside any fenced
// code block wins, and everything from that token to the end of the input is
// trimmed (including the trigger token itself). Callers that want to display
// the removed fragment can read CleanResult.Removed.
func StripFraming(s string) CleanResult {
	if s == "" {
		return CleanResult{Cleaned: s}
	}

	// Build a mask of byte ranges that fall inside a fenced code block. We
	// walk the regex matches in order and mark [start, end) as protected.
	protected := buildProtectedRanges(s)

	// Find the earliest framing token whose start byte is NOT inside a
	// protected range. We check both the close-tag and parameter-tag patterns
	// and pick whichever match starts first.
	earliest := -1
	var trigger string

	for _, idx := range closeTagPattern.FindAllStringIndex(s, -1) {
		if isInsideRanges(idx[0], protected) {
			continue
		}
		if earliest == -1 || idx[0] < earliest {
			earliest = idx[0]
			trigger = s[idx[0]:idx[1]]
		}
		break
	}

	for _, idx := range parameterTagPattern.FindAllStringIndex(s, -1) {
		if isInsideRanges(idx[0], protected) {
			continue
		}
		if earliest == -1 || idx[0] < earliest {
			earliest = idx[0]
			trigger = s[idx[0]:idx[1]]
		}
		break
	}

	if earliest == -1 {
		return CleanResult{Cleaned: s}
	}

	cleaned := strings.TrimRight(s[:earliest], " \t\r\n")
	removed := s[earliest:]

	return CleanResult{
		Cleaned:  cleaned,
		Stripped: true,
		Removed:  removed,
		Trigger:  trigger,
	}
}
