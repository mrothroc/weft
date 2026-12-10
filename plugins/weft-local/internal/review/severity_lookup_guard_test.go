package review

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// TestGuard_NoRawSeverityCostLookup closes the CLASS of defect where a severity
// is used to index the cost table (or to key a severity count) WITHOUT being
// normalized first, so a non-canonical severity silently costs zero.
//
// It fails, naming file:line, on either shape:
//
//	(i)  any IndexExpr whose map operand resolves to SeverityCost (bare, or
//	     package-qualified through any alias such as review./gate./code./
//	     internalreview.), however that index is wrapped — wrapped in
//	     NormalizeSeverity or not. The single sanctioned exception is the
//	     function SeverityCostOf in this package (wefthq.dev/weft/plugins/
//	     weft-local/internal/review), which must ALSO carry the
//	     `severity-cost-lookup` marker comment; it is the one place the table
//	     may be indexed raw and the one place callers must route through;
//	(ii) a severity-keyed counting shape `m[x.Severity]++` or `m[x.Severity] +=`
//	     where the index is a raw `.Severity` selector.
//
// The file set is DERIVED from source, not re-listed: the plugins/weft-local
// tree is walked from the module root resolved relative to THIS test file, and
// every non-generated .go file is parsed. _test.go files ARE included, because a
// test can index the table too (two did). A new raw lookup in a new file is
// therefore caught without editing this guard.
//
// Both shapes are scanned across the WHOLE file, not just function bodies: every
// declaration is inspected, including package-level var/const initializers and
// package-level func literals, so `var x = SeverityCost["high"]` cannot ship
// uncovered. The only exempt region is the sanctioned helper's own FuncDecl body.
//
// It fails on a degenerate scan (zero files parsed, or the sanctioned helper was
// not found) rather than passing vacuously.

// guardSanctionedHelper is the ONLY function permitted to index SeverityCost
// raw. The exemption requires BOTH this exact name in package review AND the
// guardSanctionedMarker comment; a marker alone, or the name alone, is not
// enough and is reported as a violation.
const guardSanctionedHelper = "SeverityCostOf"

// guardSanctionedPackage is the import path of the package that owns the
// sanctioned helper. A function named guardSanctionedHelper living anywhere
// else does not qualify for the exemption.
const guardSanctionedPackage = "wefthq.dev/weft/plugins/weft-local/internal/review"

// guardSanctionedMarker marks the one place raw indexing of SeverityCost is
// allowed. It must appear in the comment set of the enclosing declaration.
const guardSanctionedMarker = "severity-cost-lookup"

// guardGeneratedSuffixes are filenames produced by code generation; they are not
// hand-edited and are skipped.
var guardGeneratedSuffixes = []string{"_gen.go", ".gen.go", "_generated.go"}

func TestGuard_NoRawSeverityCostLookup(t *testing.T) {
	root := weftLocalRoot(t)
	files := goFilesUnder(t, root)
	if len(files) == 0 {
		t.Fatalf("guard scanned zero .go files under %s; a degenerate scan must not pass", root)
	}

	fset := token.NewFileSet()
	type parsedFile struct {
		path string
		file *ast.File
	}
	var parsed []parsedFile
	for _, path := range files {
		name := filepath.Base(path)
		if hasAnySuffix(name, guardGeneratedSuffixes) {
			continue
		}
		af, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		parsed = append(parsed, parsedFile{path: path, file: af})
	}

	helperFound := false
	var violations []string
	for _, pf := range parsed {
		sanctioned := isSanctionedFile(pf.path, pf.file)

		// First pass: identify the ONE sanctioned helper FuncDecl. Only its own
		// body is exempt from shape (i) and shape (ii); every other node in the
		// file — including package-level GenDecl initializers (var/const) and
		// package-level func literals — is scanned.
		var helperBody *ast.BlockStmt
		for _, decl := range pf.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if sanctioned && fn.Name.Name == guardSanctionedHelper &&
				declHasComment(fn, guardSanctionedMarker) {
				helperFound = true
				helperBody = fn.Body
				break
			}
		}

		// Second pass: scan the WHOLE file for both shapes, skipping only the
		// sanctioned helper's body.
		ast.Inspect(pf.file, func(n ast.Node) bool {
			if n == nil {
				return true
			}
			// Skip the sanctioned helper's body entirely: it is the one place the
			// table may be indexed raw.
			if helperBody != nil {
				if body, ok := n.(*ast.BlockStmt); ok && body == helperBody {
					return false
				}
			}
			// (i) raw cost-table index. ONLY the sanctioned helper may index the
			// table, however the index is wrapped.
			if idx, ok := n.(*ast.IndexExpr); ok && resolvesToSeverityCost(idx.X) {
				violations = append(violations, loc(fset, idx.Pos())+
					": raw SeverityCost lookup indexed by "+exprText(fset, idx.Index)+
					" outside the sanctioned "+guardSanctionedHelper+
					" helper (route it through "+guardSanctionedHelper+")")
				return true
			}
			// (ii) raw severity-keyed counting.
			if loc, ok := rawSeverityCount(fset, n); ok {
				violations = append(violations, loc)
			}
			return true
		})
	}

	if !helperFound {
		t.Fatalf("guard did not find the sanctioned %s in %s; the scan has drifted and must not pass",
			guardSanctionedHelper, guardSanctionedPackage)
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("raw severity lookups found (%d); normalize the severity before indexing:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// resolvesToSeverityCost reports whether an index map operand names the cost
// table, bare or through any package alias.
func resolvesToSeverityCost(x ast.Expr) bool {
	switch e := x.(type) {
	case *ast.Ident:
		return e.Name == "SeverityCost"
	case *ast.SelectorExpr:
		return e.Sel != nil && e.Sel.Name == "SeverityCost"
	}
	return false
}

// isSanctionedFile reports whether the parsed file is part of the package that
// owns the sanctioned helper, judged by its package clause plus its directory
// (the file must live under weft-local/internal/review).
func isSanctionedFile(path string, f *ast.File) bool {
	if f.Name == nil || f.Name.Name != "review" {
		return false
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	return strings.HasSuffix(dir, "plugins/weft-local/internal/review")
}

// rawSeverityCount flags `m[x.Severity]++`, `m[x.Severity] += n`, i.e. a
// severity-keyed counting shape whose index is a raw .Severity selector.
func rawSeverityCount(fset *token.FileSet, n ast.Node) (string, bool) {
	var idx *ast.IndexExpr
	var target ast.Expr
	switch s := n.(type) {
	case *ast.IncDecStmt:
		if ie, ok := s.X.(*ast.IndexExpr); ok {
			idx, target = ie, s.X
		}
	case *ast.AssignStmt:
		if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
			return "", false
		}
		if s.Tok != token.ADD_ASSIGN && s.Tok != token.SUB_ASSIGN {
			return "", false
		}
		if ie, ok := s.Lhs[0].(*ast.IndexExpr); ok {
			idx, target = ie, s.Lhs[0]
		}
	}
	if idx == nil || target == nil {
		return "", false
	}
	sel, ok := idx.Index.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Severity" {
		return "", false
	}
	// A normalized index would be a CallExpr, not a bare selector, so reaching
	// here means it is raw.
	return loc(fset, idx.Pos()) + ": severity-keyed counting uses a raw .Severity index (" +
		exprText(fset, idx) + "); normalize it first", true
}

// declHasComment reports whether a declaration's doc comment (or any line
// comment directly above it) contains marker.
func declHasComment(fn *ast.FuncDecl, marker string) bool {
	if fn.Doc != nil && strings.Contains(fn.Doc.Text(), marker) {
		return true
	}
	return false
}

// weftLocalRoot resolves the plugins/weft-local directory from THIS test file's
// own location, so the guard does not hardcode an absolute path.
func weftLocalRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed; cannot resolve the module root")
	}
	// thisFile = <root>/plugins/weft-local/internal/review/severity_lookup_guard_test.go
	reviewDir := filepath.Dir(thisFile)
	root := filepath.Clean(filepath.Join(reviewDir, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "internal", "review")); err != nil {
		t.Fatalf("resolved weft-local root %s does not contain internal/review: %v", root, err)
	}
	return root
}

// goFilesUnder walks root and returns every .go file, sorted.
func goFilesUnder(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.Strings(files)
	return files
}

func hasAnySuffix(name string, suffixes []string) bool {
	for _, s := range suffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

func loc(fset *token.FileSet, pos token.Pos) string {
	return fset.Position(pos).String()
}

func exprText(fset *token.FileSet, e ast.Expr) string {
	if e == nil {
		return ""
	}
	start := fset.Position(e.Pos())
	end := fset.Position(e.End())
	src, err := os.ReadFile(start.Filename)
	if err != nil {
		return "<unreadable>"
	}
	if start.Offset < 0 || end.Offset > len(src) || start.Offset >= end.Offset {
		return "<range>"
	}
	return string(src[start.Offset:end.Offset])
}
