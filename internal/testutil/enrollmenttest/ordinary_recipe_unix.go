//go:build unix

package enrollmenttest

import (
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const ordinaryRecipe = "enrollment-overlay"
const enrollmentScopeImport = "wefthq.dev/weft/internal/daemon/sqliteuri"

type anchorEdit struct {
	File, Fault, Anchor, Before, After string
	Line                               int
}

type recipeSource struct {
	name, input, original, source string
	origins                       []int
	anchors                       map[string]bool
	edits                         []anchorEdit
}

type ordinaryComposition struct {
	repo  string
	base  map[string]string
	files map[string]*recipeSource
	err   error
}

func (c *ordinaryComposition) load(name string) *recipeSource {
	if s := c.files[name]; s != nil {
		return s
	}
	if c.err != nil {
		return nil
	}
	path := filepath.Join(c.repo, name)
	original, err := ReadFixtureFile(path)
	if err != nil {
		c.err = err
		return nil
	}
	input, body := name, original
	if mutant := c.base[path]; mutant != "" {
		input = mutant
		body, err = ReadFixtureFile(mutant)
		if err != nil {
			c.err = err
			return nil
		}
	}
	s := &recipeSource{name: name, input: input, original: string(original), source: string(body), anchors: map[string]bool{}}
	for i := range strings.Count(s.source, "\n") + 1 {
		s.origins = append(s.origins, i+1)
	}
	c.files[name] = s
	return s
}

func sourceLine(source string, offset int) int {
	return 1 + strings.Count(source[:offset], "\n")
}

func (s *recipeSource) replace(fault, anchor, replacement string) error {
	if s.anchors[anchor] {
		return fmt.Errorf("duplicate enrollment overlay anchor: recipe=%q fault=%q file=%q anchor=%q", ordinaryRecipe, fault, s.name, anchor)
	}
	s.anchors[anchor] = true
	matches := anchorOffsets(s.source, anchor)
	if len(matches) != 1 {
		return s.mismatch(fault, anchor, matches)
	}
	s.replaceAt(fault, anchor, matches[0], len(anchor), replacement)
	return nil
}

func anchorOffsets(source, anchor string) []int {
	var matches []int
	for from := 0; from < len(source); {
		index := strings.Index(source[from:], anchor)
		if index < 0 {
			break
		}
		matches = append(matches, from+index)
		from += index + len(anchor)
	}
	return matches
}

func (s *recipeSource) replaceAt(fault, anchor string, offset, length int, replacement string) {
	first := sourceLine(s.source, offset) - 1
	last := sourceLine(s.source, offset+length) - 1
	origin := s.origins[first]
	lines := slices.Clone(s.origins[:first])
	for range strings.Count(replacement, "\n") + 1 {
		lines = append(lines, origin)
	}
	s.origins = append(lines, s.origins[last+1:]...)
	s.edits = append(s.edits, anchorEdit{
		File: s.name, Fault: fault, Anchor: anchor, Line: origin,
		Before: s.source[offset : offset+length], After: replacement,
	})
	s.source = s.source[:offset] + replacement + s.source[offset+length:]
}

func (s *recipeSource) mismatch(fault, anchor string, offsets []int) error {
	var message strings.Builder
	fmt.Fprintf(&message, "enrollment overlay anchor mismatch: recipe=%q fault=%q file=%q anchor=%q matches=%d (want 1)", ordinaryRecipe, fault, s.name, anchor, len(offsets))
	original := strings.Split(s.original, "\n")
	offset := strings.Index(s.original, anchor)
	if offset < 0 {
		offset = 0
	}
	expected := sourceLine(s.original, offset)
	fmt.Fprintf(&message, "\n  expected %s:%d: %q", s.name, expected, original[expected-1])
	lines := strings.Split(s.source, "\n")
	for _, found := range offsets {
		line := sourceLine(s.source, found) - 1
		fmt.Fprintf(&message, "\n  matched %s:%d: %q", s.input, s.origins[line], lines[line])
	}
	if len(offsets) == 0 {
		center := min(expected-1, len(lines)-1)
		for i, origin := range s.origins {
			if origin >= expected {
				center = i
				break
			}
		}
		// If the exact statement changed, prefer a unique nearby source landmark.
		for _, delta := range []int{-1, 1, -2, 2} {
			candidate := expected - 1 + delta
			if candidate < 0 || candidate >= len(original) || len(strings.TrimSpace(original[candidate])) < 8 {
				continue
			}
			if hits := anchorOffsets(s.source, original[candidate]); len(hits) == 1 {
				center = min(max(sourceLine(s.source, hits[0])-1-delta, 0), len(lines)-1)
				break
			}
		}
		for line := max(center-1, 0); line <= min(center+1, len(lines)-1); line++ {
			fmt.Fprintf(&message, "\n  nearest %s:%d: %q", s.input, s.origins[line], lines[line])
		}
	}
	return fmt.Errorf("%s", message.String())
}

func (s *recipeSource) importName(path, alias string) (string, error) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, s.input, s.source, parser.ImportsOnly)
	if err != nil {
		return "", err
	}
	for _, spec := range file.Imports {
		if spec.Path.Value == strconv.Quote(path) {
			if spec.Name != nil {
				if spec.Name.Name == "_" || spec.Name.Name == "." {
					return "", fmt.Errorf("%s requires a named import for %s", s.name, path)
				}
				return spec.Name.Name, nil
			}
			return filepath.Base(path), nil
		}
	}
	declaration := "\nimport " + strconv.Quote(path)
	if alias != "" {
		declaration = "\nimport " + alias + " " + strconv.Quote(path)
	}
	s.replaceAt("import", path, fs.Position(file.Name.End()).Offset, 0, declaration)
	return alias, nil
}

func (c *ordinaryComposition) put(name, fault, anchor, replacement string) {
	s := c.load(name)
	if s != nil && c.err == nil {
		c.err = s.replace(fault, anchor, replacement)
	}
}

func (c *ordinaryComposition) append(name, fault, source string) {
	if s := c.load(name); s != nil && c.err == nil {
		s.replaceAt(fault, "end of file", len(s.source), 0, "\n"+source)
	}
}

func (c *ordinaryComposition) useImport(name, path, alias string) string {
	if s := c.load(name); s != nil && c.err == nil {
		alias, c.err = s.importName(path, alias)
	}
	return alias
}

func (c *ordinaryComposition) guard(name string, scenario OrdinaryScenario) string {
	return c.useImport(name, enrollmentScopeImport, "enrollmentScope") + ".EnrollmentScenarioIs(" + strconv.Quote(string(scenario)) + ")"
}
