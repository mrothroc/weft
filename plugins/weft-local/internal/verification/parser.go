package verification

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrNoCriteriaParsed is returned by ParseAcceptanceCriteria and ParseSteps
// when the input is non-empty but contains no recognized sectioned-format
// content, so zero items were extracted. It exists to keep that case
// distinguishable from genuinely empty input: a zero-item result with a nil
// error reads as "this task has no acceptance criteria", while the truth is
// "this input was not understood".
var ErrNoCriteriaParsed = errors.New("acceptance criteria present but no sections parsed")

// ParsedAC is the structured result of parsing acceptance criteria.
type ParsedAC struct {
	Structural []StructuralCheck
	NoStub     []NoStubCheck
	Behavioral []BehavioralCheck
}

// StructuralCheck verifies file existence or content patterns.
type StructuralCheck struct {
	Type    string // "file_exists", "grep_match", "package_declaration"
	Target  string // file path
	Pattern string // for grep_match
}

// NoStubCheck verifies that code is not placeholder/stub.
type NoStubCheck struct {
	Description string
	File        string
	Pattern     string
}

// BehavioralCheck is an executable command with expected outcome.
type BehavioralCheck struct {
	Command          string
	ExpectedExitCode int
	Description      string
}

// goCommandGrammar is the single source of the go-command extraction
// core shared by goTestRe (sectioned AC parsing, this file) and
// goCommandRe (ParseSteps, steps.go): an optionally-backticked
// `go test|vet|build ...` command followed by an optional
// "passes"/"pass"/"succeeds" suffix, capturing the bare command.
//
// The two consumers wrap it with intentionally different anchors —
// characterized divergences, each pinned by its own tests:
//
//   - goTestRe requires a leading "- " bullet on the RAW line (so an
//     indented bullet is treated as a description-only check) and
//     tolerates trailing whitespace via `\s*$`.
//   - goCommandRe (steps.go) makes the bullet optional and matches the
//     TRIMMED line; because the bullet group is optional the match is
//     not anchored to the line start, so a command embedded mid-line is
//     still extracted.
const goCommandGrammar = "`?(go\\s+(?:test|vet|build)\\s+[^`]+?)`?\\s*(?:passes|pass|succeeds)?"

var (
	fileExistsRe  = regexp.MustCompile("(?i)^-\\s+File\\s+exists?:\\s*`?(.+?)`?\\s*$")
	goTestRe      = regexp.MustCompile("(?i)^-\\s+" + goCommandGrammar + "\\s*$")
	packageDeclRe = regexp.MustCompile("(?i)^-\\s+Package\\s+declaration:\\s*`?(.+?)`?\\s*$")
	noStubTodoRe  = regexp.MustCompile("(?i)^-\\s+No\\s+TODO\\s+comments?\\s+in\\s+`?(.+?)`?\\s*$")
)

// ParseAcceptanceCriteria splits AC text into structured check items.
//
// The only recognized input format is sectioned text: lines following a
// bolded section header naming **Structural:**, **No-stub:** or
// **Behavioral:**. Anything else yields zero items.
//
// Three states are distinguished at the call boundary:
//
//  1. Empty (or whitespace-only) input returns an empty ParsedAC and a nil
//     error.
//  2. Input yielding N>0 items returns them with a nil error.
//  3. Non-empty input yielding zero items returns ErrNoCriteriaParsed (wrapped
//     with the byte count), so it cannot present as state 1.
func ParseAcceptanceCriteria(ac string) (*ParsedAC, error) {
	if strings.TrimSpace(ac) == "" {
		return &ParsedAC{}, nil
	}

	sections := splitSections(ac)
	parsed := &ParsedAC{}

	for _, line := range sections["structural"] {
		if m := fileExistsRe.FindStringSubmatch(line); m != nil {
			parsed.Structural = append(parsed.Structural, StructuralCheck{
				Type:   "file_exists",
				Target: strings.TrimSpace(m[1]),
			})
			continue
		}
		if m := packageDeclRe.FindStringSubmatch(line); m != nil {
			parsed.Structural = append(parsed.Structural, StructuralCheck{
				Type:    "package_declaration",
				Pattern: strings.TrimSpace(m[1]),
			})
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimSpace(line), "- ")
		if trimmed != "" {
			parsed.Structural = append(parsed.Structural, StructuralCheck{
				Type:    "grep_match",
				Pattern: trimmed,
			})
		}
	}

	for _, line := range sections["no-stub"] {
		if m := noStubTodoRe.FindStringSubmatch(line); m != nil {
			parsed.NoStub = append(parsed.NoStub, NoStubCheck{
				Description: strings.TrimPrefix(strings.TrimSpace(line), "- "),
				File:        strings.TrimSpace(m[1]),
				Pattern:     "TODO",
			})
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimSpace(line), "- ")
		if trimmed != "" {
			parsed.NoStub = append(parsed.NoStub, NoStubCheck{
				Description: trimmed,
			})
		}
	}

	for _, line := range sections["behavioral"] {
		if m := goTestRe.FindStringSubmatch(line); m != nil {
			cmd := strings.TrimSpace(m[1])
			parsed.Behavioral = append(parsed.Behavioral, BehavioralCheck{
				Command:          cmd,
				ExpectedExitCode: 0,
				Description:      strings.TrimPrefix(strings.TrimSpace(line), "- "),
			})
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimSpace(line), "- ")
		if trimmed != "" {
			parsed.Behavioral = append(parsed.Behavioral, BehavioralCheck{
				Description: trimmed,
			})
		}
	}

	if len(parsed.Structural)+len(parsed.NoStub)+len(parsed.Behavioral) == 0 {
		return nil, fmt.Errorf("%w: %d bytes of acceptance criteria, none in a recognized "+
			"sectioned format (**Structural:**/**No-stub:**/**Behavioral:**)",
			ErrNoCriteriaParsed, len(ac))
	}

	return parsed, nil
}

func splitSections(ac string) map[string][]string {
	sections := map[string][]string{
		"structural": nil,
		"no-stub":    nil,
		"behavioral": nil,
	}

	current := ""
	for _, line := range strings.Split(ac, "\n") {
		lower := strings.ToLower(strings.TrimSpace(line))
		if strings.Contains(lower, "structural") && strings.Contains(lower, "**") {
			current = "structural"
			continue
		}
		if strings.Contains(lower, "no-stub") && strings.Contains(lower, "**") {
			current = "no-stub"
			continue
		}
		if strings.Contains(lower, "behavioral") && strings.Contains(lower, "**") {
			current = "behavioral"
			continue
		}
		if current != "" && strings.TrimSpace(line) != "" {
			sections[current] = append(sections[current], line)
		}
	}

	return sections
}
