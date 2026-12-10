package plugin

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// scanInvocationIDs follows the repository's AST/WalkDir guard pattern. It scans
// non-test Go files across modules, excluding fixture/support and hidden trees.
// Recognised forms: keyed Request literals from internal/plugin, core/plugin and
// core/plugin/transport (including a missing RequestID), and RequestID assignments
// on directly declared Request variables or
// parameters. Every ID expression must directly call google/uuid.NewString();
// constants, concatenations, fmt/time calls and indirect/helper expressions fail
// closed. Imports may be renamed. This is syntax checking, not whole-program
// dataflow: aliases of request variables, custom type aliases, factories returning
// requests, and request object reuse require review. It does not certify arbitrary
// external Send callers. There are currently no allowed fresh-ID helpers. The
// one non-invocation shape is an empty Request returned beside a non-nil error
// from a function declared (Request, error): a decoder's error-path value.
func scanInvocationIDs(corpus fs.FS) ([]string, error) {
	var problems []string
	files := 0
	err := fs.WalkDir(corpus, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", "test", "testdata", "testutil", "servertest":
				return fs.SkipDir
			}
			if name != "." && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		files++
		fset := token.NewFileSet()
		source, err := fs.ReadFile(corpus, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, name, source, 0)
		if err != nil {
			return err
		}
		imports := map[string]string{}
		for _, spec := range file.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			alias := path.Base(p)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = p
		}
		isRequest := func(expr ast.Expr) bool {
			if ptr, ok := expr.(*ast.StarExpr); ok {
				expr = ptr.X
			}
			switch typ := expr.(type) {
			case *ast.Ident:
				return typ.Name == "Request" && (path.Dir(name) == "internal/plugin" || path.Dir(name) == "core/plugin" || path.Dir(name) == "core/plugin/transport")
			case *ast.SelectorExpr:
				pkg, ok := typ.X.(*ast.Ident)
				return ok && typ.Sel.Name == "Request" && (imports[pkg.Name] == "wefthq.dev/weft/internal/plugin" || imports[pkg.Name] == "wefthq.dev/weft/core/plugin" || imports[pkg.Name] == "wefthq.dev/weft/core/plugin/transport")
			}
			return false
		}
		check := func(pos token.Pos, expr ast.Expr) {
			if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 0 {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewString" {
					if pkg, ok := sel.X.(*ast.Ident); ok && imports[pkg.Name] == "github.com/google/uuid" {
						return
					}
				}
			}
			problems = append(problems, fmt.Sprintf("%s:%d: invocation RequestID must directly call uuid.NewString()", name, fset.Position(pos).Line))
		}
		// A zero Request returned beside a non-nil error, from a function
		// declared (Request, error), is a decoder's "no request" value, never
		// an invocation. Nested function literals are judged by their own type.
		failureZero := map[*ast.CompositeLit]bool{}
		var markFailureReturns func(typ *ast.FuncType, body *ast.BlockStmt)
		markFailureReturns = func(typ *ast.FuncType, body *ast.BlockStmt) {
			if body == nil {
				return
			}
			var results []ast.Expr
			if typ.Results != nil {
				for _, field := range typ.Results.List {
					for range max(1, len(field.Names)) {
						results = append(results, field.Type)
					}
				}
			}
			var errIdent ast.Expr
			if len(results) == 2 {
				errIdent = results[1]
			}
			declared := len(results) == 2 && isRequest(results[0])
			if id, ok := errIdent.(*ast.Ident); !ok || id.Name != "error" {
				declared = false
			}
			ast.Inspect(body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					markFailureReturns(n.Type, n.Body)
					return false
				case *ast.ReturnStmt:
					if !declared || len(n.Results) != 2 {
						return true
					}
					if nilErr, ok := n.Results[1].(*ast.Ident); ok && nilErr.Name == "nil" {
						return true
					}
					if lit, ok := n.Results[0].(*ast.CompositeLit); ok && len(lit.Elts) == 0 && isRequest(lit.Type) {
						failureZero[lit] = true
					}
				}
				return true
			})
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				markFailureReturns(fn.Type, fn.Body)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isRequest(lit.Type) || failureZero[lit] {
				return true
			}
			var id ast.Expr
			for _, elt := range lit.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "RequestID" {
						id = kv.Value
					}
				}
			}
			// This authenticated framing client does not call plugin Send: its
			// per-connection LeaseRootRandom nonce is bound into the proof/query.
			if name == "core/plugin/lease_root_client.go" {
				if nonce, ok := id.(*ast.Ident); ok && nonce.Name == "nonce" {
					return true
				}
			}
			check(lit.Pos(), id)
			return true
		})
		// Scope each identifier inventory to its function, so a response named
		// req in another function is not mistaken for an invocation request.
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			requests := map[string]bool{}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Field:
					if isRequest(n.Type) {
						for _, id := range n.Names {
							requests[id.Name] = true
						}
					}
				case *ast.ValueSpec:
					for i, value := range n.Values {
						if unary, ok := value.(*ast.UnaryExpr); ok && unary.Op == token.AND {
							value = unary.X
						}
						if lit, ok := value.(*ast.CompositeLit); ok && isRequest(lit.Type) && i < len(n.Names) {
							requests[n.Names[i].Name] = true
						}
					}
					if isRequest(n.Type) {
						for _, id := range n.Names {
							requests[id.Name] = true
						}
					}
				case *ast.AssignStmt:
					for i, rhs := range n.Rhs {
						if unary, ok := rhs.(*ast.UnaryExpr); ok && unary.Op == token.AND {
							rhs = unary.X
						}
						if lit, ok := rhs.(*ast.CompositeLit); ok && isRequest(lit.Type) && i < len(n.Lhs) {
							if id, ok := n.Lhs[i].(*ast.Ident); ok {
								requests[id.Name] = true
							}
						}
					}
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if stmt, ok := n.(*ast.AssignStmt); ok {
					for i, lhs := range stmt.Lhs {
						if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "RequestID" {
							if id, ok := sel.X.(*ast.Ident); ok && requests[id.Name] && i < len(stmt.Rhs) {
								check(lhs.Pos(), stmt.Rhs[i])
							}
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err == nil && files == 0 {
		err = fmt.Errorf("empty Go corpus")
	}
	return problems, err
}

func TestProductionInvocationIDsFresh(t *testing.T) {
	problems, err := scanInvocationIDs(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestInvocationIDGuardPositiveControl(t *testing.T) {
	corpus := fstest.MapFS{"consumer.go": &fstest.MapFile{Data: []byte(`package consumer
import (p "wefthq.dev/weft/internal/plugin"; coreplugin "wefthq.dev/weft/core/plugin"; wire "wefthq.dev/weft/core/plugin/transport"; u "github.com/google/uuid"; "fmt"; "time")
func invoke() {
 _ = &p.Request{RequestID: "fixed"}
 _ = &p.Request{RequestID: fmt.Sprintf("call-%d", time.Now().UnixNano())}
 _ = &p.Request{RequestID: u.NewString()}
 _ = &coreplugin.Request{RequestID: "fixed"}
 _ = &wire.Request{RequestID: "fixed"}
 _ = &coreplugin.Request{RequestID: u.NewString()}
 _ = &wire.Request{RequestID: u.NewString()}
}
`)}}
	problems, err := scanInvocationIDs(corpus)
	if err != nil || len(problems) != 4 || !strings.Contains(problems[0], "consumer.go:4:") || !strings.Contains(problems[1], "consumer.go:5:") || !strings.Contains(problems[2], "consumer.go:7:") || !strings.Contains(problems[3], "consumer.go:8:") {
		t.Fatalf("guard did not identify all planted defects: %v (err=%v)", problems, err)
	}
	for _, problem := range problems {
		t.Log(problem)
	}
}

// A zero Request returned beside a failure is the "no request" value of a
// decoder's error path, not an invocation. Every other empty literal, and a
// zero Request returned with a literal nil error, still fails closed.
func TestInvocationIDGuardAcceptsOnlyZeroRequestOnFailureReturn(t *testing.T) {
	corpus := fstest.MapFS{"decoder.go": &fstest.MapFile{Data: []byte(`package decoder
import (wire "wefthq.dev/weft/core/plugin/transport"; "errors")
func read() (wire.Request, error) { return wire.Request{}, errors.New("refused") }
func readErr(err error) (wire.Request, error) { return wire.Request{}, err }
func succeedEmpty() (wire.Request, error) { return wire.Request{}, nil }
func build() wire.Request { return wire.Request{} }
func pair() (wire.Request, wire.Request) { return wire.Request{}, wire.Request{} }
func notErr() (wire.Request, string) { return wire.Request{}, "error" }
func nested() (wire.Request, error) { f := func() (wire.Request, int) { return wire.Request{}, 1 }; _ = f; return wire.Request{}, errors.New("x") }
func assign() { r := wire.Request{}; _ = r }
func keyed() (wire.Request, error) { return wire.Request{Method: "m"}, errors.New("x") }
`)}}
	problems, err := scanInvocationIDs(corpus)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, problem := range problems {
		lines = append(lines, strings.SplitN(problem, ": ", 2)[0])
	}
	want := []string{"decoder.go:5", "decoder.go:6", "decoder.go:7", "decoder.go:7", "decoder.go:8", "decoder.go:9", "decoder.go:10", "decoder.go:11"}
	if strings.Join(lines, ",") != strings.Join(want, ",") {
		t.Fatalf("guard flagged %v, want %v", lines, want)
	}
}
