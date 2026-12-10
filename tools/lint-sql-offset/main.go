// Command lint-sql-offset ensures all SQLite offset paging routes through the
// one helper that always emits a preceding limit clause.
//
// What counts as SQL paging. A string literal is flagged
// only when an offset occurrence inside it is in an SQL context. The clause
// shape is the pre-existing one (a whitespace-delimited offset, or a
// literal-initial one immediately followed by a clause delimiter), and ANY of
// these must additionally hold:
//
//	(i)   the occurrence is the exact UPPERCASE OFFSET. This repository writes
//	      its SQL in uppercase, so uppercase is a signal prose does not produce;
//	      it keeps " OFFSET;", " OFFSET 5)", and a literal-final " OFFSET"
//	      (a fragment later concatenated with a bound value).
//	(ii)  any-case occurrence followed by optional whitespace and a bind
//	      placeholder ("?" or "$<digits>"), which keeps lowercased SQL such as
//	      " offset ?".
//	(iii) the literal also contains an UPPERCASE whole-word SQL keyword
//	      (SELECT, FROM, WHERE, ORDER BY, GROUP BY, JOIN, LIMIT).
//
// Everything else is prose and passes: "at offset %d", "rerun with --offset %d",
// "more results from offset 5", "Offset must be >= 0", "(page offset)". A
// `--offset` command-line flag is never SQL, and needs no special case: the
// clause shape requires whitespace (or literal start) immediately before the
// token, and a flag carries a '-' there.
//
// Residual limitation, stated rather than hidden: lowercased SQL whose offset
// clause carries a numeric or %d-bound value with no bind placeholder and no
// uppercase keyword in the same literal is NOT detected, e.g.
// fmt.Sprintf("select a from t limit 10 offset %d", n). This is a deliberate
// consequence of the measured fact that this repository's SQL is uppercase
// (a case-insensitive search for "select ... from" inside a Go string literal
// over non-test files returns nothing); the guard is a lint over this corpus,
// not a SQL parser. A site in that shape is caught by review, and its author can
// record an intentional exception with the escape below.
//
// Escape hatch: a comment carrying the marker name `lint-allow` (spelled here
// without its colon so this doc comment is not itself read as a marker) plus a
// non-empty reason, on the same line as the offending literal or on the line
// immediately above it, exempts that literal alone. The reason must be
// non-empty -- an empty or whitespace-only reason is refused with exit 2 rather
// than treated as an exemption, so a marker cannot silence a site by accident.
// A marker that suppresses no literal is stale and is also refused with exit 2
// (naming its file and line), so the set of exemptions cannot grow silently.
// Exemptions are visible in the diff because the marker lives in source at the
// site.
//
// Exit codes: 0 no violation; 1 an unauthorized paging literal; 2 could not
// evaluate (parse failure, vacuous scan, empty-reason marker, stale marker).
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// This file is scanned by the guard like any other, so the patterns split
// "OFF" + "SET" to avoid containing clause-shaped literals themselves.
//
// The three clause-shape patterns below are the pre-existing offsetClause
// generalized over case. The `[[:space:]]`-prefixed branch is what excludes a
// `--offset` flag payload (a '-' sits where the whitespace must be), and the
// `^`-anchored branch requires a following delimiter, so a bare "OFFSET"
// keyword constant is not a clause.
var offsetClauseAnyCase = regexp.MustCompile(`(?i)([[:space:]]OFF` + `SET([[:space:]?;),]|$)|^OFF` + `SET[[:space:]?;),])`)

// offsetClauseUppercase is disjunct (i). It is case-SENSITIVE on purpose: an
// uppercase OFFSET is the repository's SQL convention, so it alone is a signal.
var offsetClauseUppercase = regexp.MustCompile(`([[:space:]]OFF` + `SET([[:space:]?;),]|$)|^OFF` + `SET[[:space:]?;),])`)

// offsetPlaceholder is disjunct (ii): any-case occurrence followed by optional
// whitespace and a bind placeholder.
var offsetPlaceholder = regexp.MustCompile(`(?i)([[:space:]]OFF` + `SET[[:space:]]*(\?|\$[0-9])|^OFF` + `SET[[:space:]]*(\?|\$[0-9]))`)

// uppercaseKeyword is disjunct (iii): an UPPERCASE whole-word SQL keyword. It
// is case-sensitive for the same reason as offsetClauseUppercase, and that is
// what keeps prose such as "more results from offset 5" from being flagged.
var uppercaseKeyword = regexp.MustCompile(`\b(SELECT|FROM|WHERE|ORDER[[:space:]]+BY|GROUP[[:space:]]+BY|JOIN|LIMIT)\b`)

// allowMarker is the per-site escape. Its text is the marker name followed by a
// colon; the reason after the colon must be non-empty.
const allowMarker = "lint-allow" + ":"

type config struct {
	emitterFile string
	emitterFunc string
}

var productionConfig = config{
	emitterFile: "core/sqlpaging/paging.go",
	emitterFunc: "Append",
}

type finding struct {
	file string
	line int
	fn   string
	text string
}

// marker records a lint-allow comment: the line its reason sits on, the line it
// targets (its own line, and the next line when the comment stands alone), and
// the reason itself.
type marker struct {
	line       int
	targetLine int
	reason     string
}

// exempts reports whether this marker is attached to the given literal line.
func (m marker) exempts(line int) bool {
	return line == m.line || line == m.targetLine
}

// markerError is a marker that cannot exempt anything: an empty reason, or a
// valid marker whose target carries no flagged literal (stale).
type markerError struct {
	file   string
	line   int
	reason string
}

type report struct {
	violations  []finding
	stale       []markerError
	exemptions  int
	filesParsed int
	literals    int
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	switch name {
	case "vendor", "testdata":
		return true
	}
	return false
}

func isGeneratedName(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

// literalIsSQL reports whether a literal carries an offset occurrence in an SQL
// context. See the package header for the rule and its residual limitation.
func literalIsSQL(value string) bool {
	if !offsetClauseAnyCase.MatchString(value) {
		return false
	}
	if offsetClauseUppercase.MatchString(value) {
		return true
	}
	if offsetPlaceholder.MatchString(value) {
		return true
	}
	return uppercaseKeyword.MatchString(value)
}

// isStandaloneCommentLine reports whether a source line is only a comment, so a
// marker on it also authorizes the literal on the next line.
func isStandaloneCommentLine(srcLines map[int]string, line int) bool {
	code, ok := srcLines[line]
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "//") {
		return true
	}
	if strings.HasPrefix(trimmed, "/*") {
		return strings.HasSuffix(trimmed, "*/")
	}
	return false
}

// clampPos keeps a marker's target line inside the file.
func clampPos(line, max int) int {
	if line < 1 {
		return 1
	}
	if line > max {
		return max
	}
	return line
}

// parseMarkers collects every lint-allow comment with its target line, plus
// every marker whose reason is empty or whitespace-only (an error, not an
// exemption). A standalone comment also targets the line below it; a trailing
// comment targets only its own line.
func parseMarkers(fset *token.FileSet, f *ast.File, srcLines map[int]string) ([]marker, []markerError) {
	var markers []marker
	var bad []markerError
	lastLine := fset.Position(f.End()).Line
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			idx := strings.Index(c.Text, allowMarker)
			if idx < 0 {
				continue
			}
			reason := strings.TrimSpace(c.Text[idx+len(allowMarker):])
			reason = strings.TrimSpace(strings.TrimSuffix(reason, "*/"))
			line := fset.Position(c.Pos()).Line
			if reason == "" {
				bad = append(bad, markerError{line: line, reason: "empty reason"})
				continue
			}
			m := marker{line: line, targetLine: line, reason: reason}
			if isStandaloneCommentLine(srcLines, line) {
				m.targetLine = clampPos(line+1, lastLine)
			}
			markers = append(markers, m)
		}
	}
	return markers, bad
}

func scan(root string, cfg config) (report, error) {
	result := report{}
	fset := token.NewFileSet()
	var paths []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || isGeneratedName(name) {
			return nil
		}

		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return report{}, err
	}

	// Each file is read ONCE, after the walk, and the same bytes feed both the
	// parser and the marker line scan, so the two cannot disagree about the
	// file's content, and no filesystem read happens inside the walk callback.
	for _, path := range paths {
		srcBytes, err := os.ReadFile(path) // #nosec G304 -- path was enumerated by the walk of the scan root above.
		if err != nil {
			return report{}, err
		}
		file, err := parser.ParseFile(fset, path, srcBytes, parser.ParseComments)
		if err != nil {
			return report{}, fmt.Errorf("parse %s: %w", path, err)
		}
		if ast.IsGenerated(file) {
			continue
		}
		result.filesParsed++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return report{}, err
		}
		rel = filepath.ToSlash(rel)

		srcLines := map[int]string{}
		for i, text := range strings.Split(string(srcBytes), "\n") {
			srcLines[i+1] = text
		}

		var funcs []*ast.FuncDecl
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				funcs = append(funcs, fn)
			}
		}

		markers, badReasons := parseMarkers(fset, file, srcLines)
		for _, b := range badReasons {
			result.stale = append(result.stale, markerError{file: rel, line: b.line, reason: b.reason})
		}

		// allowed[line] holds the reason for a line exempted by a marker.
		allowed := map[int]string{}
		usedMarker := map[int]bool{}
		for _, m := range markers {
			allowed[m.line] = m.reason
			allowed[m.targetLine] = m.reason
		}

		var fileViolations []finding
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil || !literalIsSQL(value) {
				return true
			}
			result.literals++
			line := fset.Position(lit.Pos()).Line
			fnName := enclosingFunc(funcs, lit.Pos())
			if _, ok := allowed[line]; ok {
				// Record which marker did the exempting, so a marker that
				// suppresses nothing can be reported stale.
				for _, m := range markers {
					if m.exempts(line) {
						usedMarker[m.line] = true
					}
				}
				result.exemptions++
				return true
			}
			if rel == cfg.emitterFile && fnName == cfg.emitterFunc {
				return true
			}
			fileViolations = append(fileViolations, finding{
				file: rel, line: line, fn: fnName, text: value,
			})
			return true
		})
		for _, m := range markers {
			if !usedMarker[m.line] {
				result.stale = append(result.stale, markerError{file: rel, line: m.line, reason: m.reason})
			}
		}
		result.violations = append(result.violations, fileViolations...)
	}
	sort.Slice(result.stale, func(i, j int) bool {
		if result.stale[i].file != result.stale[j].file {
			return result.stale[i].file < result.stale[j].file
		}
		return result.stale[i].line < result.stale[j].line
	})
	sort.Slice(result.violations, func(i, j int) bool {
		if result.violations[i].file != result.violations[j].file {
			return result.violations[i].file < result.violations[j].file
		}
		return result.violations[i].line < result.violations[j].line
	})
	return result, nil
}

func enclosingFunc(funcs []*ast.FuncDecl, pos token.Pos) string {
	for _, fn := range funcs {
		if fn.Pos() <= pos && pos < fn.End() {
			return fn.Name.Name
		}
	}
	return ""
}

func run(root string, cfg config) int {
	report, err := scan(root, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-sql-offset:", err)
		return 2
	}
	if report.filesParsed == 0 || report.literals == 0 {
		fmt.Fprintf(os.Stderr, "lint-sql-offset: vacuous scan: parsed %d Go files and found %d paging-keyword literals; check the repository root and scanner configuration\n", report.filesParsed, report.literals)
		return 2
	}
	if len(report.stale) > 0 {
		fmt.Fprintf(os.Stderr, "lint-sql-offset: %d unusable lint-allow marker(s) (empty reason, or a marker that suppresses no paging literal):\n", len(report.stale))
		for _, m := range report.stale {
			fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", m.file, m.line, m.reason)
		}
		return 2
	}
	if len(report.violations) > 0 {
		fmt.Fprintf(os.Stderr, "lint-sql-offset: %d unauthorized paging-keyword string literal(s); route paging through %s:\n", len(report.violations), cfg.emitterFunc)
		for _, finding := range report.violations {
			where := finding.file
			if finding.fn != "" {
				where += " (func " + finding.fn + ")"
			}
			fmt.Fprintf(os.Stderr, "  %s:%d  %s: %q\n", finding.file, finding.line, where, finding.text)
		}
		return 1
	}
	fmt.Printf("lint-sql-offset: OK (%d Go files; %d paging-keyword literals; one authorized emitter plus %d per-site marker(s))\n", report.filesParsed, report.literals, report.exemptions)
	return 0
}

func main() {
	os.Exit(run(".", productionConfig))
}
