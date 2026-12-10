// Package gosource provides small go/parser helpers for test packages
// that inspect Go source files — typically neutrality invariants that
// scan a directory for reserved vocabulary or forbidden imports.
//
// The helpers return errors instead of taking a *testing.T so callers
// stay in control of failure reporting and the package remains usable
// from non-test tooling if ever needed.
package gosource

import (
	"go/ast"
	"go/parser"
	"go/token"
)

// ParseFile parses src as a single Go source file (comments included)
// and returns the AST. path is used only for error positions.
func ParseFile(path string, src []byte) (*ast.File, error) {
	return parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments)
}

// MaskComments returns a copy of src in which every byte belonging to a
// comment is replaced with a space, except newlines, which are kept so
// line numbers in the masked output still match the original source.
// The input slice is never mutated.
//
// Vocabulary scanners use this so prose in comments (which may
// legitimately mention reserved words when explaining a guard) does not
// trip identifier-level checks.
func MaskComments(path string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	masked := append([]byte(nil), src...)
	for _, group := range file.Comments {
		for _, comment := range group.List {
			start := fset.PositionFor(comment.Pos(), false).Offset
			end := fset.PositionFor(comment.End(), false).Offset
			for i := start; i < end && i < len(masked); i++ {
				if masked[i] != '\n' {
					masked[i] = ' '
				}
			}
		}
	}
	return masked, nil
}
