// Command lint-home-resolution rejects Go source that resolves the invoking
// user's home directory without going through the HOME environment variable.
//
// # Why this guard exists
//
// Isolation-checked runs — `make check` and the deploy gates — run under a
// fresh per-run HOME created by tools/check-runtime-isolation/run-isolated
// (KB eb256a90). The checker watches that per-run HOME/.weft, so a test that
// leaks into $HOME/.weft is caught and operator weft calls on the real
// ~/.weft no longer pollute a run. That equivalence holds only while every
// home lookup goes through $HOME. A lookup through os/user (user.Current,
// user.Lookup, …) or a raw getpwuid consult reads the account database and
// silently returns the real home, defeating the substitution.
//
// # What is matched
//
// The scan is AST-based, so prose and string literals that merely mention
// os/user do not false-positive (a raw-text grep cannot tell them apart):
//
//   - a real import of "os/user" (including an aliased or dot import), and
//   - a selector on the local name bound to that import whose member is one of
//     Current, Lookup, LookupId, LookupGroup, LookupGroupId, and
//   - an identifier named getpwuid or getpwuid_r (the libc path, reached
//     without importing os/user).
//
// # Scope and fail-closed
//
// Every non-vendored .go file under the repository root is scanned, including
// _test.go files and every go.work module. vendor/, testdata/ and hidden trees
// are skipped (tools/internal/lintwalk), and generated *.gen.go /
// *_generated.go files are skipped like the sibling guards. If the walk finds
// zero .go files (wrong root, moved tree), the guard exits 2 rather than
// reporting a vacuous clean.
//
// LINT_HOME_RESOLUTION_EXTRA_FILES (newline/space/tab/comma-separated) appends
// extra files, absolute or root-relative, scanned without exemptions; the
// Makefile selftest uses it to inject an offender at a temp path.
//
// There is no suppression marker: a baseline-empty guard must not carry a
// silent bypass. A future exception would be added deliberately, with review.
//
// Exit codes: 0 = clean, 1 = one or more bypasses, 2 = operational or vacuous
// failure. Self-tests: tools/lint-home-resolution/main_test.go (Makefile target
// lint-home-resolution-selftest), following the same convention as the other
// lint guards.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"wefthq.dev/weft/tools/internal/lintwalk"
)

const (
	// osUserImportPath is the standard-library package that resolves the
	// account database instead of $HOME.
	osUserImportPath = "os/user"

	// extraFilesEnv appends injected files to the scan for the selftest.
	extraFilesEnv = "LINT_HOME_RESOLUTION_EXTRA_FILES"
)

// osUserSelectors are the os/user entry points that resolve a home directory
// (or an account) from the system database rather than $HOME.
var osUserSelectors = map[string]bool{
	"Current":       true,
	"Lookup":        true,
	"LookupId":      true,
	"LookupGroup":   true,
	"LookupGroupId": true,
}

// getpwuidNames are the libc entry points the guard rejects by name. They can
// be reached through cgo or //go:linkname without importing os/user.
var getpwuidNames = map[string]bool{
	"getpwuid":   true,
	"getpwuid_r": true,
}

// finding is one home-resolution bypass.
type finding struct {
	file   string
	line   int
	rule   string
	detail string
}

func isGenerated(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

// extraFiles returns the injected paths from extraFilesEnv.
func extraFiles() []string {
	return strings.FieldsFunc(os.Getenv(extraFilesEnv), func(r rune) bool {
		return r == '\n' || r == ' ' || r == '\t' || r == ','
	})
}

// scanFile parses one file and returns every home-resolution bypass.
func scanFile(fset *token.FileSet, path string) ([]finding, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []finding

	// Local names bound to the os/user import, so a selector is attributed to
	// the import rather than to any variable called "user".
	osUserNames := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		imp, ok := n.(*ast.ImportSpec)
		if !ok {
			return true
		}
		value, uErr := strconv.Unquote(imp.Path.Value)
		if uErr != nil || value != osUserImportPath {
			return true
		}
		name := "user"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		pos := fset.Position(imp.Pos())
		out = append(out, finding{path, pos.Line, "os/user import", `import "` + osUserImportPath + `" resolves the account database, not $HOME`})
		if name != "_" && name != "." {
			osUserNames[name] = true
		}
		return true
	})

	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || !osUserNames[id.Name] || !osUserSelectors[sel.Sel.Name] {
			return true
		}
		pos := fset.Position(sel.Pos())
		out = append(out, finding{path, pos.Line, "os/user lookup", id.Name + "." + sel.Sel.Name + " bypasses $HOME"})
		return true
	})

	ast.Inspect(f, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || !getpwuidNames[id.Name] {
			return true
		}
		pos := fset.Position(id.Pos())
		out = append(out, finding{path, pos.Line, "getpwuid", id.Name + " bypasses $HOME"})
		return true
	})

	return out, nil
}

// scan walks root and returns every bypass plus the count of files scanned. A
// transient parse failure on one file is skipped (the build catches syntax
// errors); an injected extra file that cannot be parsed is an error.
func scan(root string) (findings []finding, filesScanned int, err error) {
	fset := token.NewFileSet()
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && (lintwalk.SkipDir(d.Name()) || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isGenerated(d.Name()) {
			return nil
		}
		filesScanned++
		vs, scanErr := scanFile(fset, path)
		if scanErr != nil {
			return nil
		}
		findings = append(findings, vs...)
		return nil
	})
	if walkErr != nil {
		return nil, 0, walkErr
	}
	for _, extra := range extraFiles() {
		vs, scanErr := scanFile(fset, extra)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("injected file %s: %w", extra, scanErr)
		}
		filesScanned++
		findings = append(findings, vs...)
	}
	return findings, filesScanned, nil
}

func main() {
	// Always scan from the repository root (the Makefile invokes this with no
	// arguments); a fixed root keeps the path untainted for gosec's
	// path-traversal analysis, matching the other lint guards.
	os.Exit(run("."))
}

// run scans root and returns the process exit code: 0 = clean, 1 = one or more
// bypasses, 2 = operational/vacuous failure. It is the single source of truth
// for the guard's pass/fail decision, so the self-test can assert both a
// rejection and each fail-closed arm.
func run(root string) int {
	findings, filesScanned, err := scan(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-home-resolution:", err)
		return 2
	}
	if filesScanned == 0 {
		fmt.Fprintf(os.Stderr, "lint-home-resolution: scanned ZERO .go files under %q — the tree was moved "+
			"or the guard is pointed at the wrong root (it would be vacuous).\n", root)
		return 2
	}
	if len(findings) == 0 {
		fmt.Printf("lint-home-resolution: OK (%d .go files; no home lookup bypasses $HOME)\n", filesScanned)
		return 0
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].file != findings[j].file {
			return findings[i].file < findings[j].file
		}
		return findings[i].line < findings[j].line
	})
	fmt.Fprintf(os.Stderr, "lint-home-resolution: %d home-resolution bypass(es) — resolve through "+
		"$HOME (os.Getenv(\"HOME\") / os.UserHomeDir), not the account database:\n", len(findings))
	for _, f := range findings {
		fmt.Fprintf(os.Stderr, "  %s:%d  %s: %s\n", f.file, f.line, f.rule, f.detail)
	}
	fmt.Fprintf(os.Stderr, "\nRemove the os/user import (or getpwuid call); resolve through $HOME instead.\n")
	return 1
}
