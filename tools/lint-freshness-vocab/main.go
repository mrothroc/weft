// Command lint-freshness-vocab fails when a Go source file emits a host
// binary-freshness state, reason code, evaluation mode or currency scope as a
// bare string literal instead of referencing the internal/freshness vocabulary.
//
// # Why this guard exists
//
// The freshness wire values ("stale", "dirty_build", "source", …) are read by
// operators and scripts from the daemon_freshness envelope, so their spelling is
// a contract. Declaring them once in internal/freshness only helps if the
// producers actually use that declaration: a second bare literal at an emission
// site is exactly the drift the vocabulary package was created to remove. The
// vocabulary's own test pins the values; this guard keeps consumers from
// re-inventing them.
//
// # What this guard checks
//
// It scans every .go file under the repository root (skipping vendor/,
// testdata/, hidden trees, generated files and _test.go files, and the
// internal/freshness declaration site itself) and reports two rule classes:
//
//	rule 1 — reason-code census. A string literal whose value equals one of the
//	  freshness REASON codes is a violation in ANY scanned file. Reason codes
//	  are distinctive (every one contains "_") so this rule is value-based and
//	  needs no knowledge of imports. It is deliberately NOT applied to states,
//	  modes or scopes: "current", "disabled", "stale", "source" and
//	  "distribution" are ordinary English words that occur legitimately.
//
//	rule 2 — importer field rule. In a file that IMPORTS internal/freshness,
//	  a bare string literal that feeds a freshness-typed field is a violation.
//	  The matched shapes are: an assignment to a
//	  freshness/reason/mode/scope selector, a composite-literal key of that
//	  name, either side of an ==/!= comparison against such a selector, a case
//	  clause of a switch whose tag is such a selector, and an argument to a
//	  local function whose parameter is a freshness kind (the `fail(reason
//	  freshness.Reason)` emitter). Importing the vocabulary does NOT exempt a
//	  file from rule 1: a bare "dirty_build" in an importer is the bypass this
//	  guard exists to close.
//
// The importer gate is what makes rule 2 precise: field names like "Reason" and
// "Mode" are common (gate EvaluationError, install plan entries, provenance
// modes), so a name-only rule over the whole tree is wall-to-wall false
// positives. Only four files import the vocabulary, and after conversion they
// carry no bare freshness literals.
//
// # Fail-closed
//
// The guard exits 2 (never 0) when it cannot evaluate the tree:
//
//   - the walk finds zero .go files,
//   - the walk finds zero importers of internal/freshness (the emitters were
//     moved or the guard is pointed at the wrong root — a vacuous pass),
//   - any vocabulary enumerator is empty, or
//   - internal/mcp/stale_binary.go was not among the scanned files (the
//     canonical emitter is gone from scope).
//
// # Escape hatch
//
// A line containing "weft:allow-freshness-vocab" is suppressed. The escape is
// line-scoped, mirroring the sibling guards. Use it only for a genuinely
// load-bearing literal — none exist today.
//
// Exit codes: 0 = clean, 1 = one or more violations, 2 = operational/vacuous
// failure. Self-tests: tools/lint-freshness-vocab/main_test.go (Makefile target
// lint-freshness-vocab-selftest), following the same convention as the other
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

	"wefthq.dev/weft/internal/freshness"
	"wefthq.dev/weft/tools/internal/lintwalk"
)

const (
	// freshnessImportPath identifies the single declaration site. A file that
	// imports it is subject to rule 2.
	freshnessImportPath = "wefthq.dev/weft/internal/freshness"

	// freshnessDir is the declaration site, relative to the scan root. It is
	// exempt from both rules (it is where the literals are supposed to live).
	freshnessDir = "internal/freshness"

	// anchorFile is the canonical emitter. If the walk does not reach it, the
	// scan is not covering the producers and exits 2.
	anchorFile = "internal/mcp/stale_binary.go"

	// allowToken suppresses a finding on the same source line.
	allowToken = "weft:allow-freshness-vocab"
)

// freshnessFieldNames are the selector/field names rule 2 treats as carrying a
// freshness value. Lower- and upper-case forms cover the wire struct tags
// (json:"freshness") and the Go field names alike.
var freshnessFieldNames = map[string]bool{
	"freshness":      true,
	"Freshness":      true,
	"reason":         true,
	"Reason":         true,
	"mode":           true,
	"Mode":           true,
	"evaluationMode": true,
	"EvaluationMode": true,
	"currencyScope":  true,
	"CurrencyScope":  true,
}

// freshnessKindNames are the internal/freshness type names a function parameter
// may carry to mark it as a freshness emitter (the `fail(reason
// freshness.Reason)` closure).
var freshnessKindNames = map[string]bool{
	"Reason":        true,
	"State":         true,
	"Mode":          true,
	"CurrencyScope": true,
}

// finding is one bare-literal violation.
type finding struct {
	file  string
	line  int
	rule  int
	value string
}

// vocabulary is the freshness wire vocabulary the guard checks against. It is
// built from internal/freshness in defaultVocabulary; taking it as a parameter
// lets the self-test drive the empty-enumerator fail-closed arm deterministically
// (a real empty vocabulary package would not compile).
type vocabulary struct {
	reasons        []string
	states         []string
	modes          []string
	currencyScopes []string
}

// defaultVocabulary reads the four enumerators from the internal/freshness
// declaration site — the guard never re-parses a second list.
func defaultVocabulary() vocabulary {
	v := vocabulary{
		reasons:        toStrings(freshness.AllReasons()),
		states:         toStrings(freshness.AllStates()),
		modes:          toStrings(freshness.AllModes()),
		currencyScopes: toStrings(freshness.AllCurrencyScopes()),
	}
	return v
}

func toStrings[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = string(s)
	}
	return out
}

// scanResult carries the walk counters the fail-closed decision needs.
type scanResult struct {
	filesScanned  int
	importers     int
	anchorScanned bool
	findings      []finding
}

func skipDir(name string) bool {
	return lintwalk.SkipDir(name)
}

func isGenerated(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

// scan walks root and returns every finding plus the walk counters. It never
// returns an error for a parse failure of a single file: the build guarantees
// the tree parses, and a transient edge file must not fail the lint. A real walk
// error is returned and turned into exit 2 by the caller.
func scan(root string, vocab vocabulary) (scanResult, error) {
	var res scanResult

	reasonSet := map[string]bool{}
	for _, r := range vocab.reasons {
		reasonSet[r] = true
	}

	skipAbs := filepath.Clean(filepath.Join(root, freshnessDir))
	anchorRel := filepath.FromSlash(anchorFile)

	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && (skipDir(d.Name()) || filepath.Clean(path) == skipAbs) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isGenerated(d.Name()) || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		res.filesScanned++
		if rel == anchorRel {
			res.anchorScanned = true
		}
		vs, importer, scanErr := scanFile(fset, path, reasonSet)
		if scanErr != nil {
			return nil // parse failure on one transient file: skip, do not fail the walk
		}
		if importer {
			res.importers++
		}
		res.findings = append(res.findings, vs...)
		return nil
	})
	if err != nil {
		return scanResult{}, err
	}
	return res, nil
}

// scanFile parses one file and returns its findings plus whether it imports the
// freshness vocabulary.
func scanFile(fset *token.FileSet, path string, reasonSet map[string]bool) ([]finding, bool, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, false, err
	}

	importer := false
	for _, imp := range f.Imports {
		if v, uErr := strconv.Unquote(imp.Path.Value); uErr == nil && v == freshnessImportPath {
			importer = true
		}
	}

	allowLines := collectAllowLines(fset, f)
	var out []finding

	// rule 1 — reason-code value census, any scanned file.
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		v, uErr := strconv.Unquote(lit.Value)
		if uErr != nil || !reasonSet[v] {
			return true
		}
		pos := fset.Position(lit.Pos())
		if allowLines[pos.Line] {
			return true
		}
		out = append(out, finding{file: path, line: pos.Line, rule: 1, value: v})
		return true
	})

	// rule 2 — importer field rule. Only files that import the vocabulary can
	// be holding a freshness value in a freshness-typed field.
	if importer {
		for _, lit := range ruleTwoLiterals(f) {
			v, uErr := strconv.Unquote(lit.Value)
			if uErr != nil || v == "" {
				continue
			}
			pos := fset.Position(lit.Pos())
			if allowLines[pos.Line] {
				continue
			}
			out = append(out, finding{file: path, line: pos.Line, rule: 2, value: v})
		}
	}

	return out, importer, nil
}

// collectAllowLines returns the set of line numbers carrying the escape token.
func collectAllowLines(fset *token.FileSet, f *ast.File) map[int]bool {
	lines := map[int]bool{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if !strings.Contains(c.Text, allowToken) {
				continue
			}
			start := fset.Position(c.Pos()).Line
			end := fset.Position(c.End()).Line
			for l := start; l <= end; l++ {
				lines[l] = true
			}
		}
	}
	return lines
}

// ruleTwoLiterals returns the string literals in f that feed a freshness-typed
// field, across all the shapes rule 2 covers.
func ruleTwoLiterals(f *ast.File) []*ast.BasicLit {
	// emitterNames are local functions/values whose parameter is typed by a
	// freshness kind — the `fail(reason freshness.Reason)` pattern.
	emitterNames := map[string]bool{}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Type == nil || fd.Type.Params == nil {
			continue
		}
		if paramsCarryFreshnessKind(fd.Type.Params) {
			emitterNames[fd.Name.Name] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		if fl, ok := as.Rhs[0].(*ast.FuncLit); ok && len(as.Lhs) == 1 {
			if id, ok := as.Lhs[0].(*ast.Ident); ok && funcLitParamsCarryFreshnessKind(fl) {
				emitterNames[id.Name] = true
			}
		}
		return true
	})

	var out []*ast.BasicLit
	addStrings := func(exprs ...ast.Expr) {
		for _, e := range exprs {
			if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				out = append(out, lit)
			}
		}
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			// Pair each target with its own value. A multi-value call on the
			// right (len mismatch) carries no literal to pair, so it is skipped.
			if len(node.Lhs) != len(node.Rhs) {
				return true
			}
			for i, lhs := range node.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && freshnessFieldNames[sel.Sel.Name] {
					addStrings(node.Rhs[i])
				}
			}
		case *ast.KeyValueExpr:
			if id, ok := node.Key.(*ast.Ident); ok && freshnessFieldNames[id.Name] {
				addStrings(node.Value)
			}
		case *ast.BinaryExpr:
			if node.Op != token.EQL && node.Op != token.NEQ {
				return true
			}
			if sel, ok := node.X.(*ast.SelectorExpr); ok && freshnessFieldNames[sel.Sel.Name] {
				addStrings(node.Y)
			}
			if sel, ok := node.Y.(*ast.SelectorExpr); ok && freshnessFieldNames[sel.Sel.Name] {
				addStrings(node.X)
			}
		case *ast.SwitchStmt:
			if node.Tag == nil || node.Body == nil {
				return true
			}
			sel, ok := node.Tag.(*ast.SelectorExpr)
			if !ok || !freshnessFieldNames[sel.Sel.Name] {
				return true
			}
			for _, clause := range node.Body.List {
				if cc, ok := clause.(*ast.CaseClause); ok {
					addStrings(cc.List...)
				}
			}
		case *ast.CallExpr:
			if id, ok := node.Fun.(*ast.Ident); ok && emitterNames[id.Name] {
				addStrings(node.Args...)
			}
		}
		return true
	})
	return out
}

// paramsCarryFreshnessKind reports whether any parameter is typed by a
// freshness kind (freshness.Reason, freshness.State, …).
func paramsCarryFreshnessKind(fl *ast.FieldList) bool {
	for _, field := range fl.List {
		if exprIsFreshnessKind(field.Type) {
			return true
		}
	}
	return false
}

func funcLitParamsCarryFreshnessKind(fl *ast.FuncLit) bool {
	if fl == nil || fl.Type == nil || fl.Type.Params == nil {
		return false
	}
	return paramsCarryFreshnessKind(fl.Type.Params)
}

func exprIsFreshnessKind(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Name != "freshness" {
		return false
	}
	return freshnessKindNames[sel.Sel.Name]
}

func main() {
	// Always scan from the repository root (the Makefile invokes this with no
	// arguments); a fixed root keeps the path untainted for gosec's
	// path-traversal analysis, matching the other lint guards.
	os.Exit(run("."))
}

// run scans root and returns the exit code: 0 = clean, 1 = violations,
// 2 = operational/vacuous failure. It is the single source of truth for the
// pass/fail decision, so the self-test can assert both a rejection and each
// fail-closed arm.
func run(root string) int {
	return runWith(root, defaultVocabulary())
}

// runWith is run with an injected vocabulary, so the self-test can prove the
// empty-enumerator arm without a second copy of the enumerators.
func runWith(root string, vocab vocabulary) int {
	if err := vocabularyComplete(vocab); err != nil {
		fmt.Fprintln(os.Stderr, "lint-freshness-vocab:", err)
		return 2
	}

	res, err := scan(root, vocab)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-freshness-vocab: walk error:", err)
		return 2
	}
	if res.filesScanned == 0 {
		fmt.Fprintf(os.Stderr, "lint-freshness-vocab: scanned ZERO .go files under %q — the tree was moved "+
			"or the guard is pointed at the wrong root (it would be vacuous).\n", root)
		return 2
	}
	if res.importers == 0 {
		fmt.Fprintf(os.Stderr, "lint-freshness-vocab: found ZERO importers of %s under %q — the freshness "+
			"producers are out of scope (the rule-2 check would be vacuous).\n", freshnessImportPath, root)
		return 2
	}
	if !res.anchorScanned {
		fmt.Fprintf(os.Stderr, "lint-freshness-vocab: the canonical emitter %s was not scanned under %q — "+
			"the producer is out of scope, so a clean result would be vacuous.\n", anchorFile, root)
		return 2
	}

	if len(res.findings) == 0 {
		fmt.Printf("lint-freshness-vocab: OK (%d .go files, %d importer(s) of %s; no bare freshness wire literal)\n",
			res.filesScanned, res.importers, freshnessImportPath)
		return 0
	}

	sort.Slice(res.findings, func(i, j int) bool {
		if res.findings[i].file != res.findings[j].file {
			return res.findings[i].file < res.findings[j].file
		}
		return res.findings[i].line < res.findings[j].line
	})
	fmt.Fprintf(os.Stderr, "lint-freshness-vocab: %d bare freshness wire literal(s) — reference the "+
		"internal/freshness vocabulary instead:\n", len(res.findings))
	for _, f := range res.findings {
		fmt.Fprintf(os.Stderr, "  %s:%d  rule %d  bare %q\n", f.file, f.line, f.rule, f.value)
	}
	fmt.Fprintf(os.Stderr, "\nUse freshness.State*/freshness.Reason*/freshness.Mode* (and the matching "+
		"enumeration) from %s. If a literal is genuinely load-bearing (it should not be), add %q on the "+
		"same line.\n", freshnessImportPath, allowToken)
	return 1
}

// vocabularyComplete fails when any enumerator the guard relies on is empty, so
// a hollowed-out vocabulary package cannot silently disable the guard.
func vocabularyComplete(v vocabulary) error {
	for _, e := range []struct {
		name string
		n    int
	}{
		{"AllStates", len(v.states)},
		{"AllReasons", len(v.reasons)},
		{"AllModes", len(v.modes)},
		{"AllCurrencyScopes", len(v.currencyScopes)},
	} {
		if e.n == 0 {
			return fmt.Errorf("internal/freshness.%s returned an empty list — the guard would be vacuous", e.name)
		}
	}
	return nil
}
