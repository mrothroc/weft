package docregions

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	openMarker  = regexp.MustCompile(`^<!-- weft:generated id=([A-Za-z0-9][A-Za-z0-9._-]*) -->$`)
	closeMarker = regexp.MustCompile(`^<!-- /weft:generated id=([A-Za-z0-9][A-Za-z0-9._-]*) -->$`)
)

// parseRegions recognizes marker lines outside CommonMark fenced and indented
// code blocks. Body offsets refer to the original byte slice so sync can
// substitute output without normalizing any surrounding bytes.
func parseRegions(path string, data []byte) ([]region, []Finding) {
	if !utf8.Valid(data) {
		return nil, []Finding{operationalFinding(
			"invalid_utf8", path, "", "Markdown file is not valid UTF-8.",
			"Convert the file to UTF-8 before checking generated regions.",
		)}
	}

	type activeRegion struct {
		id        string
		bodyStart int
		line      int
	}
	var active *activeRegion
	var regions []region
	var findings []Finding
	var fenceChar byte
	var fenceLen int

	for start, lineNo := 0, 1; start < len(data); lineNo++ {
		lineEnd := bytes.IndexByte(data[start:], '\n')
		fullEnd := len(data)
		contentEnd := len(data)
		if lineEnd >= 0 {
			contentEnd = start + lineEnd
			fullEnd = contentEnd + 1
		}
		if contentEnd > start && data[contentEnd-1] == '\r' {
			contentEnd--
		}
		line := data[start:contentEnd]

		if fenceChar != 0 {
			if isFenceClose(line, fenceChar, fenceLen) {
				fenceChar, fenceLen = 0, 0
			}
			start = fullEnd
			continue
		}
		if ch, count, ok := isFenceOpen(line); ok {
			fenceChar, fenceLen = ch, count
			start = fullEnd
			continue
		}
		if isIndentedCode(line) {
			start = fullEnd
			continue
		}

		trimmed := strings.TrimSpace(string(line))
		openMatch := openMarker.FindStringSubmatch(trimmed)
		closeMatch := closeMarker.FindStringSubmatch(trimmed)
		switch {
		case len(openMatch) == 2:
			if active != nil {
				findings = append(findings, policyFinding(
					"nested_region", "HIGH", path, openMatch[1],
					fmt.Sprintf("Generated region %q is nested inside region %q at line %d.", openMatch[1], active.id, lineNo),
					"Close the outer region before opening another generated region.",
				))
			} else {
				active = &activeRegion{id: openMatch[1], bodyStart: fullEnd, line: lineNo}
			}
		case len(closeMatch) == 2:
			switch {
			case active == nil:
				findings = append(findings, policyFinding(
					"unmatched_close", "HIGH", path, closeMatch[1],
					fmt.Sprintf("Closing marker for %q at line %d has no opening marker.", closeMatch[1], lineNo),
					"Add the matching opening marker or remove the closing marker.",
				))
			case active.id != closeMatch[1]:
				findings = append(findings, policyFinding(
					"mismatched_id", "HIGH", path, active.id,
					fmt.Sprintf("Region opened as %q at line %d but closes as %q at line %d.", active.id, active.line, closeMatch[1], lineNo),
					"Make the opening and closing marker ids identical.",
				))
				active = nil
			default:
				regions = append(regions, region{ID: active.id, File: path, BodyStart: active.bodyStart, BodyEnd: start})
				active = nil
			}
		case containsMarkerToken(trimmed):
			findings = append(findings, policyFinding(
				"malformed_marker", "HIGH", path, "",
				fmt.Sprintf("Text at line %d contains %q but is not an exact generated-region marker.", lineNo, markerToken),
				malformedMarkerRemedy,
			))
		}

		start = fullEnd
	}
	if active != nil {
		findings = append(findings, policyFinding(
			"unmatched_open", "HIGH", path, active.id,
			fmt.Sprintf("Opening marker for %q at line %d has no closing marker.", active.id, active.line),
			"Add the matching closing marker.",
		))
	}
	return regions, findings
}

// markerToken makes a line a marker candidate wherever it appears. The check is
// deliberately unanchored, unlike openMarker and closeMarker: a near-miss
// declaration (a real marker typed slightly wrong) must fail closed rather than
// silently become prose and leave its region unchecked. The price is that an
// unfenced mention of the syntax is a candidate too, so the remedy says how to
// mention it legitimately.
const markerToken = "weft:generated"

const malformedMarkerRemedy = "To declare a region, put exactly '<!-- weft:generated id=ID -->' or " +
	"'<!-- /weft:generated id=ID -->' alone on the line. To mention the marker syntax in prose, move " +
	"the line into a fenced code block or an indented code block, where markers are not recognized; " +
	"an inline code span does not exempt it."

func containsMarkerToken(line string) bool {
	return strings.Contains(line, markerToken)
}

func isIndentedCode(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	if line[0] == '\t' {
		return true
	}
	return len(line) >= 4 && bytes.Equal(line[:4], []byte("    "))
}

func isFenceOpen(line []byte) (byte, int, bool) {
	rest, ok := fenceCandidate(line)
	if !ok || len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return 0, 0, false
	}
	ch := rest[0]
	count := leadingCount(rest, ch)
	if count < 3 {
		return 0, 0, false
	}
	if ch == '`' && bytes.Contains(rest[count:], []byte{'`'}) {
		return 0, 0, false
	}
	return ch, count, true
}

func isFenceClose(line []byte, ch byte, minimum int) bool {
	rest, ok := fenceCandidate(line)
	if !ok || len(rest) < minimum || rest[0] != ch {
		return false
	}
	count := leadingCount(rest, ch)
	return count >= minimum && len(bytes.TrimSpace(rest[count:])) == 0
}

func fenceCandidate(line []byte) ([]byte, bool) {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	if indent > 3 || (indent < len(line) && line[indent] == '\t') {
		return nil, false
	}
	return line[indent:], true
}

func leadingCount(data []byte, ch byte) int {
	i := 0
	for i < len(data) && data[i] == ch {
		i++
	}
	return i
}

func newlineConvention(data []byte) (string, error) {
	style := ""
	for i, b := range data {
		if b != '\n' {
			continue
		}
		candidate := "\n"
		if i > 0 && data[i-1] == '\r' {
			candidate = "\r\n"
		}
		if style == "" {
			style = candidate
			continue
		}
		if style != candidate {
			return "", fmt.Errorf("mixed LF and CRLF newlines")
		}
	}
	if style == "" {
		style = "\n"
	}
	return style, nil
}
