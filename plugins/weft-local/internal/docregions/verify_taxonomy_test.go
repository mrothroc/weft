package docregions

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestVerificationFindingScopesCoverEmittedCodes(t *testing.T) {
	fset := token.NewFileSet()
	// Preserve ParseDir's production-file selection, ignoring build tags.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if file.Name.Name == "docregions" {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		t.Fatal("no docregions production sources found")
	}
	codes := map[string]bool{}
	wrappers := 0
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			if fn != nil && fn.Name.Name == "operationalFinding" {
				// This is the only supported parameter-forwarding adapter. Pin its entire
				// declaration, then inspect every call to it exactly like policyFinding.
				// Any changed adapter or new forwarding helper fails instead of being skipped.
				const wrapper = `func operationalFinding(code, file, id, description, recommendation string) Finding {
 f := policyFinding(code, "CRITICAL", file, id, description, recommendation)
 f.operational = true
 return f
}`
				expected, err := parser.ParseFile(token.NewFileSet(), "wrapper.go", "package docregions\n"+wrapper, parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				var got, want bytes.Buffer
				if err := format.Node(&got, fset, fn); err != nil {
					t.Fatal(err)
				}
				if err := format.Node(&want, token.NewFileSet(), expected.Decls[0]); err != nil {
					t.Fatal(err)
				}
				if got.String() != want.String() {
					t.Errorf("%s: cannot derive finding code: operationalFinding forwarding adapter changed", fset.Position(fn.Pos()))
				}
				wrappers++
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || !findingConstructorCall(call) {
					return true
				}
				if len(call.Args) == 0 {
					t.Errorf("%s: finding constructor without code", fset.Position(call.Pos()))
					return true
				}
				values, err := findingCodeLiterals(fn, call.Args[0])
				if err != nil {
					t.Errorf("%s: cannot derive finding code: %v", fset.Position(call.Args[0].Pos()), err)
					return true
				}
				for _, value := range values {
					code, err := strconv.Unquote(value.Value)
					if err != nil {
						t.Fatal(err)
					}
					codes[code] = true
					if _, explicit := verificationFindingScopes[code]; !explicit {
						t.Errorf("%s: emitted finding code %q has no explicit verification scope", fset.Position(value.Pos()), code)
					}
				}
				return true
			})
		}
	}
	if wrappers != 1 {
		t.Errorf("expected one checked operationalFinding adapter, got %d", wrappers)
	}
	if len(codes) == 0 {
		t.Fatal("no emitted finding codes found; drift guard did not inspect constructors")
	}
	for code := range verificationFindingScopes {
		if !codes[code] {
			t.Errorf("classified finding code %q is no longer emitted", code)
		}
	}
	t.Logf("checked %d emitted finding codes against explicit classifications", len(codes))
}

func findingConstructorCall(call *ast.CallExpr) bool {
	name, ok := call.Fun.(*ast.Ident)
	return ok && (name.Name == "policyFinding" || name.Name == "operationalFinding")
}

// findingCodeLiterals is deliberately syntactic, not a data-flow resolver.
// A variable must have one local declaration, only literal writes, and only
// constructor-argument reads, all inside its declaring block. Reject shadowing,
// parameters, closures, aliases, and other expressions rather than guess bindings.
func findingCodeLiterals(fn *ast.FuncDecl, expr ast.Expr) ([]*ast.BasicLit, error) {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return []*ast.BasicLit{lit}, nil
	}
	id, ok := expr.(*ast.Ident)
	if !ok || fn == nil || fn.Body == nil {
		return nil, fmt.Errorf("unsupported expression %T", expr)
	}
	allowed := map[*ast.Ident]bool{}
	var values []*ast.BasicLit
	var declaration token.Pos
	declarations := 0
	add := func(name *ast.Ident, rhs ast.Expr, declares bool) {
		lit, ok := rhs.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		allowed[name] = true
		values = append(values, lit)
		if declares {
			declarations++
			declaration = name.Pos()
		}
	}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false // Its identifiers are rejected by the second walk below.
		case *ast.AssignStmt:
			if len(node.Lhs) == 1 && len(node.Rhs) == 1 && (node.Tok == token.DEFINE || node.Tok == token.ASSIGN) {
				if name, ok := node.Lhs[0].(*ast.Ident); ok && name.Name == id.Name {
					add(name, node.Rhs[0], node.Tok == token.DEFINE)
				}
			}
		case *ast.ValueSpec:
			if len(node.Names) == 1 && len(node.Values) == 1 && node.Names[0].Name == id.Name {
				add(node.Names[0], node.Values[0], true)
			}
		case *ast.CallExpr:
			if findingConstructorCall(node) && len(node.Args) > 0 {
				if name, ok := node.Args[0].(*ast.Ident); ok && name.Name == id.Name {
					allowed[name] = true
				}
			}
		}
		return true
	})
	if declarations != 1 {
		return nil, fmt.Errorf("%q needs exactly one literal local declaration; got %d", id.Name, declarations)
	}
	// Require a declaration directly in a block (not an if/for initializer).
	// Every occurrence must follow that declaration inside its lexical scope;
	// a package variable cannot borrow another binding's literal initializer.
	var scope *ast.BlockStmt
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if block, ok := node.(*ast.BlockStmt); ok {
			for _, stmt := range block.List {
				switch stmt.(type) {
				case *ast.AssignStmt, *ast.DeclStmt:
					if stmt.Pos() <= declaration && declaration < stmt.End() {
						scope = block
					}
				}
			}
		}
		return true
	})
	var invalid *ast.Ident
	ast.Inspect(fn, func(node ast.Node) bool {
		if name, ok := node.(*ast.Ident); ok && name.Name == id.Name {
			if !allowed[name] || scope == nil || name.Pos() < declaration || name.Pos() >= scope.End() {
				invalid = name
			}
		}
		return true
	})
	if invalid != nil {
		return nil, fmt.Errorf("%q has unsupported uses, writes, or bindings in %s", id.Name, fn.Name.Name)
	}
	return values, nil
}

func TestFindingCodeLiteralsRejectsUnresolvedBindings(t *testing.T) {
	tests := []struct {
		name, body string
		want       int
	}{
		{"literal", `return operationalFinding("literal")`, 1},
		{"switch literals", `code := "initial"; switch flag { case true: code = "other" }; return operationalFinding(code)`, 2},
		{"var literal", `var code = "initial"; return operationalFinding(code)`, 1},
		{"function call", `return operationalFinding(makeCode())`, 0},
		{"package variable", `return operationalFinding(code)`, 0},
		{"shadowing", `code := "outer"; if flag { code := "inner"; operationalFinding(code) }; return operationalFinding(code)`, 0},
		{"uninitialized shadow", `code := "outer"; if flag { var code string; operationalFinding(code) }; return operationalFinding(code)`, 0},
		{"unrelated local", `if flag { code := "inner"; operationalFinding(code) }; return operationalFinding(code)`, 0},
		{"use before declaration", `operationalFinding(code); code := "local"; return operationalFinding(code)`, 0},
		{"if initializer", `if code := "local"; flag { operationalFinding(code) }; return operationalFinding(code)`, 0},
		{"dynamic assignment", `code := "initial"; code = makeCode(); return operationalFinding(code)`, 0},
		{"alias", `other := "initial"; code := other; return operationalFinding(code)`, 0},
		{"address escapes", `code := "initial"; change(&code); return operationalFinding(code)`, 0},
		{"closure", `code := "initial"; change := func() { code = "other" }; change(); return operationalFinding(code)`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "package fixture\nfunc probe() {"+tt.body+"}", parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			fn := file.Decls[0].(*ast.FuncDecl)
			ret := fn.Body.List[len(fn.Body.List)-1].(*ast.ReturnStmt)
			arg := ret.Results[0].(*ast.CallExpr).Args[0]
			values, err := findingCodeLiterals(fn, arg)
			if tt.want == 0 {
				if err == nil {
					t.Fatalf("unresolved code accepted: %v", values)
				}
			} else if err != nil || len(values) != tt.want {
				t.Fatalf("values=%v err=%v, want %d literals", values, err, tt.want)
			}
		})
	}
}
