// Package markdownlinks locates Markdown link destinations without rewriting
// document formatting. Offsets refer to the original source bytes.
package markdownlinks

import (
	"bytes"
	"html"
	"regexp"
	"strings"
)

type Link struct {
	Target     string
	Start, End int
	Line       int
}

type Document struct {
	Links   []Link
	Anchors map[string]bool
}

type span struct{ start, end int }

var (
	invoke         = regexp.MustCompile(`(?s)\{\{invoke\s+(?:"(?:\\.|[^"\\])*"|[^"}])*\}\}`)
	comment        = regexp.MustCompile(`(?s)<!--.*?(?:-->|$)`)
	atx            = regexp.MustCompile(`^ {0,3}#{1,6}(?:[ \t]+(.*?)[ \t]*$|$)`)
	closingHashes  = regexp.MustCompile(`[ \t]+#+[ \t]*$`)
	setext         = regexp.MustCompile(`^ {0,3}(?:=+|-+)[ \t]*$`)
	explicitAnchor = regexp.MustCompile(`(?i)<[a-z][a-z0-9-]*\b[^<>]*?\s(?:id|name)\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s"'=<>]+))`)
)

func Scan(source []byte) Document {
	body := bytes.Clone(source)
	maskBlocks(body)
	for _, pattern := range []*regexp.Regexp{invoke, comment} {
		for _, match := range pattern.FindAllIndex(body, -1) {
			mask(body[match[0]:match[1]])
		}
	}
	headingSource := bytes.Clone(body)
	maskCodeSpans(body)
	references, definitions := collectReferences(source, body)
	anchors := collectAnchors(headingSource, body)
	for _, definition := range definitions {
		mask(body[definition.start:definition.end])
	}

	doc := Document{Anchors: anchors}
	line := 1
	for i, c := range body {
		if c == '\n' {
			line++
		}
		if c != '[' || escaped(body, i) {
			continue
		}
		target, suffix, ok := linkTarget(source, body, i, references)
		if ok {
			doc.Links = append(doc.Links, Link{
				Target: DecodeDestination(string(source[target.start:target.end])),
				Start:  target.start, End: target.end, Line: line,
			})
			// The URL, optional title and explicit reference label are
			// part of this link, so don't scan them for standalone links.
			mask(body[suffix.start:suffix.end])
		}
	}
	return doc
}

func collectReferences(source, body []byte) (map[string]span, []span) {
	references := make(map[string]span)
	var definitions []span
	for offset, line := range lines(body) {
		content := blockContent(line)
		if item := listItem.FindIndex(content); item != nil {
			content = content[item[1]:]
		}
		trimmed := bytes.TrimLeft(content, " ")
		start := offset + len(line) - len(trimmed)
		if len(content)-len(trimmed) > 3 || len(trimmed) == 0 || trimmed[0] != '[' {
			continue
		}
		end := closeBracket(body, start)
		if end < 0 || end+1 >= len(body) || body[end+1] != ':' ||
			bytes.ContainsRune(body[start:end], '\n') {
			continue
		}
		position := skipSpace(body, end+2)
		if bytes.Count(body[end+2:position], []byte("\n")) > 1 {
			continue
		}
		dest, ok := destination(body, position, false)
		if !ok {
			continue
		}
		stop := destinationEnd(body, position, dest)
		lineEnd := len(body)
		if newline := bytes.IndexByte(body[stop:], '\n'); newline >= 0 {
			lineEnd = stop + newline
		}
		if tail := bytes.TrimSpace(body[stop:lineEnd]); len(tail) != 0 {
			end := titleEnd(tail, 0)
			if end < 0 || len(bytes.TrimSpace(tail[end:])) != 0 {
				continue
			}
		}
		key := referenceKey(source[start+1 : end])
		if key == "" {
			continue
		}
		if _, exists := references[key]; !exists {
			references[key] = dest
		}
		definitions = append(definitions, span{start, lineEnd})
	}
	return references, definitions
}

func linkTarget(source, body []byte, start int, refs map[string]span) (span, span, bool) {
	end := closeBracket(body, start)
	if end < 0 {
		return span{}, span{}, false
	}
	label := source[start+1 : end]
	var suffix span
	if end+1 < len(body) {
		switch body[end+1] {
		case '(':
			if dest, stop, ok := inlineDestination(body, end+2); ok {
				return dest, span{end + 1, stop}, true
			}
		case '[':
			if refEnd := closeBracket(body, end+1); refEnd >= 0 {
				suffix = span{end + 1, refEnd + 1}
				if refEnd > end+2 {
					label = source[end+2 : refEnd]
				}
			}
		}
	}
	dest, ok := refs[referenceKey(label)]
	return dest, suffix, ok
}

func inlineDestination(body []byte, start int) (span, int, bool) {
	start = skipSpace(body, start)
	dest, ok := destination(body, start, true)
	if !ok {
		return span{}, 0, false
	}
	end := destinationEnd(body, start, dest)
	next := skipSpace(body, end)
	if next > end && next < len(body) && body[next] != ')' {
		stop := titleEnd(body, next)
		if stop < 0 {
			return span{}, 0, false
		}
		next = skipSpace(body, stop)
	}
	return dest, next + 1, next < len(body) && body[next] == ')'
}

func destinationEnd(body []byte, start int, dest span) int {
	if body[start] == '<' {
		return dest.end + 1
	}
	return dest.end
}

func titleEnd(body []byte, start int) int {
	quote := body[start]
	switch quote {
	case '"', '\'':
	case '(':
		quote = ')'
	default:
		return -1
	}
	for i := start + 1; i < len(body); i++ {
		if body[i] == quote && !escaped(body, i) {
			return i + 1
		}
	}
	return -1
}

func destination(body []byte, start int, inline bool) (span, bool) {
	if start >= len(body) {
		return span{}, false
	}
	if body[start] == '<' {
		for i := start + 1; i < len(body); i++ {
			switch body[i] {
			case '>', '<':
				if !escaped(body, i) {
					return span{start + 1, i}, body[i] == '>'
				}
			case '\n', 0:
				return span{}, false
			}
		}
		return span{}, false
	}
	depth := 0
	end := start
	for end < len(body) && !isSpace(body[end]) && body[end] != 0 {
		if !escaped(body, end) {
			if body[end] == ')' && depth == 0 {
				break
			}
			if body[end] == '<' || body[end] == '>' {
				return span{}, false
			}
			switch body[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		end++
	}
	return span{start, end}, depth == 0 && (end > start || inline)
}

func closeBracket(body []byte, start int) int {
	depth := 1
	for i := start + 1; i < len(body); i++ {
		if escaped(body, i) {
			continue
		}
		switch body[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		case '\n':
			if next := skipSpace(body, i+1); bytes.ContainsRune(body[i+1:next], '\n') {
				return -1
			}
		}
	}
	return -1
}

func referenceKey(label []byte) string {
	return strings.ToLower(strings.Join(strings.Fields(DecodeDestination(string(label))), " "))
}

func DecodeDestination(raw string) string {
	var unescaped strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && isPunctuation(raw[i+1]) {
			i++
		}
		unescaped.WriteByte(raw[i])
	}
	return html.UnescapeString(unescaped.String())
}

func isPunctuation(c byte) bool {
	return c >= '!' && c <= '/' || c >= ':' && c <= '@' || c >= '[' && c <= '`' || c >= '{' && c <= '~'
}

func escaped(body []byte, at int) bool {
	start := at
	for start > 0 && body[start-1] == '\\' {
		start--
	}
	return (at-start)%2 == 1
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

func skipSpace(body []byte, at int) int {
	for at < len(body) && isSpace(body[at]) {
		at++
	}
	return at
}
