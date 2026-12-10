package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// outcomeLiteralRoots are package trees whose production files assign or compare
// State/Outcome on the asset-check and plugin-check surfaces. The walk is the
// scope. A hardcoded file list is not: a new file would otherwise be invisible
// and a green guard would certify a hole.
//
// The predicate stays "literal bound to a field named State or Outcome". Do not
// widen it to every SCREAMING_SNAKE string. internal/cli/gate.go declares
// GATE_NOT_FOUND, MALFORMED_EVIDENCE, PLUGIN_UNAVAILABLE, GATE_CANNOT_BE_DRIVEN,
// GATE_ERROR, and INVALID_INVOCATION as map values under gateExitCodes. Those
// bind to neither State nor Outcome, so this walk skips them. Weakening the
// predicate to "any screaming literal" would false-positive that map.
var outcomeLiteralRoots = []string{
	".",
	"../install",
}

// TestOutcomeLiteralsStayInConstBlocks fails if a SCREAMING_SNAKE literal is
// assigned to or compared against State or Outcome outside a const declaration.
// Reintroducing r.Outcome = "UNVERIFIABLE" in plugin_check_failure.go must fail here.
func TestOutcomeLiteralsStayInConstBlocks(t *testing.T) {
	files := outcomeLiteralProductionFiles(t, packageDir(t), outcomeLiteralRoots)
	if len(files) == 0 {
		t.Fatal("outcome literal walk found zero production files; refusing to pass an empty enumeration")
	}
	for _, path := range files {
		reportBareOutcomeLiterals(t, path)
	}
}

// TestOutcomeLiteralWalkSeesANewFile is the permanent regression for a guard
// whose scope is a hand-maintained file list. A new production file that assigns
// a bare State/Outcome literal must be reported.
//
// The probe is written inside the walked tree on purpose: a probe outside the
// walk would pass whether or not the walk works. The tree it is written into is
// a TEMP COPY of the two package trees, not the checked-out one. Writing into
// the checkout races every other package that walks the real repository under
// `go test`/make check: a walker lists the probe file and then fails with
// "no such file or directory" when this test's cleanup removes it. The scope
// under test is the walk, and the walk over a copy proves the same property
// without mutating shared source.
func TestOutcomeLiteralWalkSeesANewFile(t *testing.T) {
	base := packageDir(t)
	tmp := t.TempDir()
	cliDir := filepath.Join(tmp, "cli")
	installDir := filepath.Join(tmp, "install")
	copyProductionGoTree(t, filepath.Join(base, "."), cliDir)
	copyProductionGoTree(t, filepath.Join(base, "..", "install"), installDir)
	// Same two package trees, same relative shape as outcomeLiteralRoots, so a
	// root that fails to resolve is still caught.
	probeRoots := []string{"cli", "install"}

	path := filepath.Join(cliDir, "zz_outcome_literal_probe.go")
	body := strings.Join([]string{
		"package cli",
		"func probeOutcomeLiteral(r struct{ Outcome string }) { r.Outcome = \"TOTALLY_NEW_TOKEN\" }",
		"type kvProbe struct{ Outcome string }",
		"func probeComposite() kvProbe { return kvProbe{Outcome: \"COMPOSITE_LITERAL_TOKEN\"} }",
		`func probeRaw(r struct{ Outcome string }) { r.Outcome = ` + "`BACKTICK_TOKEN`" + ` }`,
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	files := outcomeLiteralProductionFiles(t, tmp, probeRoots)
	seen := false
	for _, f := range files {
		if f == path {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("walk did not include %s; files=%d", path, len(files))
	}
	var msgs []string
	reportBareOutcomeLiterals(&literalReport{msgs: &msgs}, path)
	if len(msgs) == 0 {
		t.Fatalf("guard did not report bare literal in %s", path)
	}
	joined := strings.Join(msgs, "\n")
	for _, token := range []string{"TOTALLY_NEW_TOKEN", "COMPOSITE_LITERAL_TOKEN", "BACKTICK_TOKEN"} {
		if !strings.Contains(joined, token) || !strings.Contains(joined, path) {
			t.Fatalf("guard report missing file or token %s: %s", token, joined)
		}
	}
}

// literalReport records Errorf without a nested *testing.T, whose Failed bit
// is not a supported way to observe a sub-check.
type literalReport struct{ msgs *[]string }

func (r *literalReport) Helper() {}
func (r *literalReport) Fatalf(format string, args ...any) {
	panic(fmt.Sprintf(format, args...))
}
func (r *literalReport) Errorf(format string, args ...any) {
	*r.msgs = append(*r.msgs, fmt.Sprintf(format, args...))
}

// packageDir is the directory holding this test file (internal/cli), resolved
// from the source location rather than from the working directory.
func packageDir(t *testing.T) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller")
	}
	return filepath.Dir(here)
}

// copyProductionGoTree copies every non-test .go file under src into dst,
// preserving relative paths. Only production files are needed: the probe walk
// never parses tests. Both sides are opened as os.Root so every read and write
// is confined to its tree.
func copyProductionGoTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	srcRoot, err := os.OpenRoot(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer func() { _ = srcRoot.Close() }()
	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatalf("open %s: %v", dst, err)
	}
	defer func() { _ = dstRoot.Close() }()
	srcFS := srcRoot.FS()
	err = fs.WalkDir(srcFS, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			return dstRoot.Mkdir(rel, 0o755)
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := fs.ReadFile(srcFS, rel)
		if err != nil {
			return err
		}
		f, err := dstRoot.Create(rel)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	})
	if err != nil {
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
}

func outcomeLiteralProductionFiles(t *testing.T, base string, roots []string) []string {
	t.Helper()
	var files []string
	for _, rel := range roots {
		root := filepath.Join(base, rel)
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() {
				if path != root && (info.Name() == "testdata" || strings.HasPrefix(info.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			name := info.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", rel, err)
		}
	}
	if len(files) == 0 {
		t.Fatalf("outcome literal walk of %v under %s found zero production files", roots, base)
	}
	return files
}

type outcomeReporter interface {
	Helper()
	Errorf(string, ...any)
	Fatalf(string, ...any)
}

func reportBareOutcomeLiterals(t outcomeReporter, path string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GenDecl:
			if node.Tok == token.CONST {
				return false
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if !isStateOrOutcome(lhs) || i >= len(node.Rhs) {
					continue
				}
				if lit, ok := screamingLiteral(node.Rhs[i]); ok {
					pos := fset.Position(node.Rhs[i].Pos())
					t.Errorf("%s:%d: bare outcome literal %q assigned outside const block", path, pos.Line, lit)
				}
			}
		case *ast.KeyValueExpr:
			key, ok := node.Key.(*ast.Ident)
			if !ok || (key.Name != "State" && key.Name != "Outcome") {
				return true
			}
			if lit, ok := screamingLiteral(node.Value); ok {
				pos := fset.Position(node.Value.Pos())
				t.Errorf("%s:%d: bare outcome literal %q in composite literal outside const block", path, pos.Line, lit)
			}
		case *ast.BinaryExpr:
			if node.Op != token.EQL && node.Op != token.NEQ {
				return true
			}
			if isStateOrOutcome(node.X) {
				if lit, ok := screamingLiteral(node.Y); ok {
					pos := fset.Position(node.Y.Pos())
					t.Errorf("%s:%d: bare outcome literal %q compared outside const block", path, pos.Line, lit)
				}
			}
			if isStateOrOutcome(node.Y) {
				if lit, ok := screamingLiteral(node.X); ok {
					pos := fset.Position(node.X.Pos())
					t.Errorf("%s:%d: bare outcome literal %q compared outside const block", path, pos.Line, lit)
				}
			}
		}
		return true
	})
}

func isStateOrOutcome(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "State" || sel.Sel.Name == "Outcome"
}

func screamingLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value := lit.Value
	if len(value) >= 2 && (value[0] == '"' || value[0] == '`') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
	if len(value) < 2 || value[0] < 'A' || value[0] > 'Z' {
		return "", false
	}
	for _, r := range value {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return "", false
		}
	}
	return value, true
}
