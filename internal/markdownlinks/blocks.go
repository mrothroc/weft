package markdownlinks

import (
	"bytes"
	"iter"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	listItem = regexp.MustCompile(`^ {0,3}(?:[-+*]|[0-9]{1,9}[.)])[ \t]+`)
	markup   = regexp.MustCompile(`<[^<>]+>|!?\[([^]]+)\](?:\([^)]*\)|\[[^]]*\])`)
)

func lines(body []byte) iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		offset := 0
		for line := range bytes.SplitAfterSeq(body, []byte("\n")) {
			if !yield(offset, bytes.TrimRight(line, "\r\n")) {
				return
			}
			offset += len(line)
		}
	}
}

func mask(body []byte) {
	for i, c := range body {
		if c != '\n' && c != '\r' {
			body[i] = 0
		}
	}
}

func blockContent(line []byte) []byte {
	for {
		trimmed := bytes.TrimLeft(line, " ")
		if len(line)-len(trimmed) > 3 || len(trimmed) == 0 || trimmed[0] != '>' {
			return line
		}
		line = trimmed[1:]
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			line = line[1:]
		}
	}
}

func maskBlocks(body []byte) {
	var fence byte
	var fenceSize int
	var listIndent int
	var paragraph bool
	for _, line := range lines(body) {
		content := blockContent(line)
		trimmed := bytes.TrimLeft(content, " \t")
		indent := len(content) - len(trimmed)
		if len(trimmed) == 0 {
			paragraph = false
			continue
		}
		if fence != 0 {
			if trimmed[0] == fence && runLength(trimmed, 0) >= fenceSize &&
				len(bytes.TrimSpace(trimmed[runLength(trimmed, 0):])) == 0 {
				fence = 0
			}
			mask(line)
			continue
		}
		if indent < listIndent {
			listIndent = 0
		}
		if item := listItem.FindIndex(content); item != nil {
			listIndent = item[1]
			trimmed = content[listIndent:]
			indent = listIndent
		}
		if indent >= listIndent+4 || bytes.HasPrefix(content[listIndent:], []byte("\t")) {
			if !paragraph {
				mask(line)
			}
			continue
		}
		if len(trimmed) > 0 && (trimmed[0] == '`' || trimmed[0] == '~') {
			size := runLength(trimmed, 0)
			if size >= 3 && (trimmed[0] != '`' || !bytes.ContainsRune(trimmed[size:], '`')) {
				fence, fenceSize = trimmed[0], size
				mask(line)
				paragraph = false
				continue
			}
		}
		paragraph = true
	}
}

func runLength(body []byte, start int) int {
	end := start + 1
	for end < len(body) && body[end] == body[start] {
		end++
	}
	return end - start
}

func maskCodeSpans(body []byte) {
	for i := 0; i < len(body); i++ {
		if body[i] != '`' || escaped(body, i) {
			continue
		}
		size := runLength(body, i)
		for j := i + size; j < len(body); j++ {
			if body[j] == '\n' && j+1 < len(body) && body[j+1] == '\n' {
				break
			}
			if body[j] != '`' {
				continue
			}
			count := runLength(body, j)
			if size == count {
				mask(body[i : j+count])
				break
			}
			j += count - 1
		}
		i += size - 1
	}
}

func collectAnchors(headingSource, body []byte) map[string]bool {
	anchors := make(map[string]bool)
	for _, match := range explicitAnchor.FindAllSubmatch(body, -1) {
		for _, identifier := range match[1:] {
			if len(identifier) > 0 {
				anchors[DecodeDestination(string(identifier))] = true
			}
		}
	}
	headings := make(map[string]bool)
	var previous []byte
	for _, line := range lines(headingSource) {
		content := blockContent(line)
		var heading []byte
		if match := atx.FindSubmatch(content); match != nil {
			heading = closingHashes.ReplaceAll(match[1], nil)
		} else if setext.Match(content) && len(previous) > 0 {
			heading = previous
		} else {
			previous = bytes.TrimSpace(content)
			continue
		}
		previous = nil
		base := headingID(string(heading))
		id := base
		for suffix := 1; headings[id]; suffix++ {
			id = base + "-" + strconv.Itoa(suffix)
		}
		headings[id] = true
		anchors[id] = true
	}
	return anchors
}

func headingID(text string) string {
	text = DecodeDestination(markup.ReplaceAllString(text, "$1"))
	var id strings.Builder
	for _, c := range strings.ToLower(strings.TrimSpace(text)) {
		switch {
		case c == ' ' || c == '\t':
			id.WriteByte('-')
		case c == '-' || c == '_' || unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.IsMark(c):
			id.WriteRune(c)
		}
	}
	return id.String()
}
