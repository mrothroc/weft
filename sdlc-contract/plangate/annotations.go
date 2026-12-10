package plangate

import (
	"iter"
	"slices"
	"strconv"
	"strings"
)

type ReferenceKind string
type Role string

const (
	Requires    ReferenceKind = "requires"
	FollowsFrom ReferenceKind = "follows-from"
	Capstone    Role          = "capstone"
	Integration Role          = "integration"
)

type Reference struct {
	Kind         ReferenceKind
	TargetTaskID string
}

type AnnotationIssue struct {
	Field string
	Line  int
}

type Annotations struct {
	References []Reference
	Roles      []Role
	Issues     []AnnotationIssue
}

// ParseAnnotations reads typed plan declarations from a task's description and acceptance criteria.
func ParseAnnotations(description, acceptanceCriteria string) Annotations {
	var annotations Annotations
	annotations.scanField(description, "description")
	annotations.scanField(acceptanceCriteria, "acceptance criteria")
	return annotations
}

func (a *Annotations) scanField(text, field string) {
	for number, line := range nonFencedLines(text) {
		a.scanVisible(line, AnnotationIssue{Field: field, Line: number})
	}
}

func nonFencedLines(text string) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		var fence byte
		var width int
		remaining := text
		for number := 1; remaining != ""; number++ {
			line, rest, hasLF := strings.Cut(remaining, "\n")
			if hasLF {
				line = strings.TrimSuffix(line, "\r")
			}
			remaining = rest
			marker, count, suffix := fenceRun(line)
			if fence != 0 {
				if marker == fence && count >= width && trimHorizontal(suffix) == "" {
					fence = 0
				}
				continue
			}
			if count >= 3 {
				fence, width = marker, count
				continue
			}
			if !yield(number, line) {
				return
			}
		}
	}
}

func fenceRun(line string) (byte, int, string) {
	visible := strings.TrimLeft(line, " ")
	if len(line)-len(visible) > 3 || visible == "" || (visible[0] != '`' && visible[0] != '~') {
		return 0, 0, ""
	}
	marker := visible[0]
	width := len(visible) - len(strings.TrimLeft(visible, string(marker)))
	return marker, width, visible[width:]
}

func (a *Annotations) scanVisible(line string, location AnnotationIssue) {
	visibleStart := 0
	for offset := 0; offset < len(line); {
		index := strings.IndexByte(line[offset:], '`')
		if index < 0 {
			break
		}
		start := offset + index
		rest := strings.TrimLeft(line[start:], "`")
		end := len(line) - len(rest)
		offset = end
		if closing := inlineEnd(rest, end-start); closing >= 0 {
			a.scanSegment(line[visibleStart:start], location)
			visibleStart = end + closing
			offset = visibleStart
		}
	}
	a.scanSegment(line[visibleStart:], location)
}

// inlineEnd returns the byte offset after the first matching backtick run.
func inlineEnd(text string, width int) int {
	for offset := 0; offset < len(text); {
		index := strings.IndexByte(text[offset:], '`')
		if index < 0 {
			break
		}
		start := offset + index
		offset = len(text) - len(strings.TrimLeft(text[start:], "`"))
		if offset-start == width {
			return offset
		}
	}
	return -1
}

func (a *Annotations) scanSegment(text string, location AnnotationIssue) {
	for {
		_, body, opened := strings.Cut(text, "[[")
		if !opened {
			return
		}
		closeAt := strings.Index(body, "]]")
		nestedAt := strings.Index(body, "[[")
		if nestedAt >= 0 && (closeAt < 0 || nestedAt < closeAt) {
			a.Issues = append(a.Issues, location)
			text = body[nestedAt:]
			continue
		}
		if closeAt < 0 {
			a.Issues = append(a.Issues, location)
			return
		}
		if !a.addAnnotation(body[:closeAt]) {
			a.Issues = append(a.Issues, location)
		}
		text = body[closeAt+2:]
	}
}

func (a *Annotations) addAnnotation(payload string) bool {
	kind, value, found := strings.Cut(payload, ":")
	if !found {
		return false
	}
	kind, value = trimHorizontal(kind), trimHorizontal(value)
	switch ReferenceKind(kind) {
	case Requires, FollowsFrom:
		if !validTaskID(value) {
			return false
		}
		reference := Reference{Kind: ReferenceKind(kind), TargetTaskID: value}
		if !slices.Contains(a.References, reference) {
			a.References = append(a.References, reference)
		}
		return true
	}
	if kind == "plan-role" && (Role(value) == Capstone || Role(value) == Integration) {
		if !slices.Contains(a.Roles, Role(value)) {
			a.Roles = append(a.Roles, Role(value))
		}
		return true
	}
	return false
}

func trimHorizontal(text string) string { return strings.Trim(text, " \t") }

func validTaskID(id string) bool {
	if len(id) == 16 && strings.IndexFunc(id, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) < 0 {
		return true
	}
	if id == "" || id[0] < '1' || id[0] > '9' {
		return false
	}
	_, err := strconv.ParseInt(id, 10, 64)
	return err == nil
}
