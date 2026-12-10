package mcp

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This is a syntactic repository guard, not interprocedural dataflow analysis.
// Scan raw source across build tags; test drivers may supply an override, but
// production callers must use the zero-option factory delegation.
func TestPreparationTimeoutProductionCallsiteGuard(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("cannot find workspace root")
		}
		root = parent
	}
	for _, module := range []string{".", "core", "sdlc-contract"} {
		if _, err := os.Stat(filepath.Join(root, module, "go.mod")); err != nil {
			t.Fatal(err)
		}
	}
	findings, err := scanPreparationTimeoutCallsites(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}

func scanPreparationTimeoutCallsites(root string) ([]string, error) {
	var findings []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "test" || entry.Name() == "testdata" || entry.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, nil, 0)
		if err != nil {
			return err
		}
		report := func(node ast.Node, reason string) {
			findings = append(findings, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), set.Position(node.Pos()).Line, reason))
		}
		for _, declaration := range file.Decls {
			fn, _ := declaration.(*ast.FuncDecl)
			factory := filepath.Clean(rel) == filepath.Join("internal", "mcp", "daemon_dispatch_service.go") && daemonToolReceiver(fn)
			allowed := func(name string) bool { return factory && fn.Name.Name == name }
			directCalls := make(map[*ast.SelectorExpr]bool)
			ast.Inspect(declaration, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
						directCalls[selector] = true
					}
				}
				return true
			})
			ast.Inspect(declaration, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.SelectorExpr:
					if (n.Sel.Name == "ForegroundDispatchServiceWithOptions" || n.Sel.Name == "newDispatchService") && !directCalls[n] {
						report(n, "factory method capture requires guard review")
					}
				case *ast.CompositeLit:
					if preparationOptionsType(n.Type) && len(n.Elts) != 0 {
						report(n, "production options must be empty (positional literals are forbidden too)")
					}
				case *ast.KeyValueExpr:
					key, ok := n.Key.(*ast.Ident)
					if ok && key.Name == "PreparationTimeout" {
						value, ok := n.Value.(*ast.SelectorExpr)
						if !allowed("newDispatchService") || !ok || !namedIdentifier(value.X, "options") || value.Sel.Name != "PreparationTimeout" {
							report(n, "unexpected production PreparationTimeout population")
						}
					}
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						if selector, ok := lhs.(*ast.SelectorExpr); ok && selector.Sel.Name == "PreparationTimeout" {
							report(n, "production PreparationTimeout assignment")
						}
					}
				case *ast.IncDecStmt:
					if selector, ok := n.X.(*ast.SelectorExpr); ok && selector.Sel.Name == "PreparationTimeout" {
						report(n, "production PreparationTimeout mutation")
					}
				case *ast.TypeSpec:
					if preparationOptionsType(n.Type) {
						report(n, "options aliases require guard review")
					}
				case *ast.CallExpr:
					selector, ok := n.Fun.(*ast.SelectorExpr)
					if !ok {
						break
					}
					switch selector.Sel.Name {
					case "ForegroundDispatchServiceWithOptions":
						if !allowed("ForegroundDispatchService") || !namedIdentifier(selector.X, "t") || len(n.Args) != 2 || !emptyPreparationOptions(n.Args[1]) {
							report(n, "unexpected options-aware production caller")
						}
					case "newDispatchService":
						if !allowed("dispatchService") && !allowed("ForegroundDispatchServiceWithOptions") || !namedIdentifier(selector.X, "t") {
							report(n, "unexpected private dispatch factory caller")
						} else if len(n.Args) != 1 && (len(n.Args) != 2 || (!emptyPreparationOptions(n.Args[1]) || !allowed("dispatchService")) && (!namedIdentifier(n.Args[1], "options") || !allowed("ForegroundDispatchServiceWithOptions"))) {
							report(n, "unexpected private dispatch factory options")
						}
					}
				}
				return true
			})
		}
		return nil
	})
	return findings, err
}

func daemonToolReceiver(fn *ast.FuncDecl) bool {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	return ok && namedIdentifier(star.X, "DaemonTool")
}

func namedIdentifier(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func preparationOptionsType(expr ast.Expr) bool {
	if selector, ok := expr.(*ast.SelectorExpr); ok {
		return selector.Sel.Name == "DispatchServiceOptions"
	}
	return namedIdentifier(expr, "DispatchServiceOptions")
}

func emptyPreparationOptions(expr ast.Expr) bool {
	literal, ok := expr.(*ast.CompositeLit)
	return ok && preparationOptionsType(literal.Type) && len(literal.Elts) == 0
}

func TestPreparationTimeoutProductionCallsiteGuardFixtures(t *testing.T) {
	factoryPath := filepath.Join("internal", "mcp", "daemon_dispatch_service.go")
	for _, tc := range []struct {
		name, path, source, want string
	}{
		{"zero_delegation", factoryPath, `package mcp
func (t *DaemonTool) ForegroundDispatchService(w any) any { return t.ForegroundDispatchServiceWithOptions(w, DispatchServiceOptions{}) }`, ""},
		{"forwarding", factoryPath, `package mcp
func (t *DaemonTool) newDispatchService(w any, options DispatchServiceOptions) any { return dispatch.NewService(dispatch.Deps{PreparationTimeout: options.PreparationTimeout}) }`, ""},
		{"pool_zero", factoryPath, `package mcp
func (t *DaemonTool) dispatchService() any { return t.newDispatchService(nil, DispatchServiceOptions{}) }`, ""},
		{"override_forwarding", factoryPath, `package mcp
func (t *DaemonTool) ForegroundDispatchServiceWithOptions(w any, options DispatchServiceOptions) any { return t.newDispatchService(w, options) }`, ""},
		{"keyed", filepath.Join("core", "caller.go"), `package caller
var x = mcp.DispatchServiceOptions{PreparationTimeout: 2}`, "production options must be empty"},
		{"positional_alias_import", filepath.Join("sdlc-contract", "caller.go"), `package caller
import renamed "wefthq.dev/weft/internal/mcp"
var x = renamed.DispatchServiceOptions{2}`, "production options must be empty"},
		{"assignment", filepath.Join("internal", "app", "caller.go"), `package app
func f() { options.PreparationTimeout = duration }`, "PreparationTimeout assignment"},
		{"increment", "caller.go", `package app
func f() { options.PreparationTimeout++ }`, "PreparationTimeout mutation"},
		{"unknown_options", "caller.go", `package app
func f() { tool.ForegroundDispatchServiceWithOptions(nil, options) }`, "unexpected options-aware production caller"},
		{"method_capture", "caller.go", `package app
var f = tool.ForegroundDispatchServiceWithOptions`, "factory method capture requires guard review"},
		{"private_method_capture", factoryPath, `package mcp
func (t *DaemonTool) dispatchService() { f := t.newDispatchService; f(nil) }`, "factory method capture requires guard review"},
		{"unexpected_private", factoryPath, `package mcp
func (t *DaemonTool) other() { t.newDispatchService(nil) }`, "unexpected private dispatch factory caller"},
		{"spoofed_factory", filepath.Join("internal", "other", "daemon_dispatch_service.go"), `package mcp
func (t *DaemonTool) newDispatchService() { _ = dispatch.Deps{PreparationTimeout: options.PreparationTimeout} }`, "unexpected production PreparationTimeout population"},
		{"wrong_forwarded_value", factoryPath, `package mcp
func (t *DaemonTool) newDispatchService() { _ = dispatch.Deps{PreparationTimeout: duration} }`, "unexpected production PreparationTimeout population"},
		{"alias", "caller.go", `package app
type Hidden = mcp.DispatchServiceOptions`, "options aliases require guard review"},
		{"test_file", filepath.Join("internal", "app", "caller_test.go"), `package app
var x = mcp.DispatchServiceOptions{PreparationTimeout: 2}`, ""},
		{"test_tree", filepath.Join("test", "e2e", "driver.go"), "deliberately invalid Go", ""},
		{"testdata", filepath.Join("internal", "mcp", "testdata", "fixture.go"), "deliberately invalid Go", ""},
		{"component_not_substring", filepath.Join("internal", "contest", "caller.go"), `package contest
var x = mcp.DispatchServiceOptions{PreparationTimeout: 2}`, "production options must be empty"},
		{"all_build_tags", "caller.go", "//go:build never_enabled\n\npackage app\nvar x = mcp.DispatchServiceOptions{2}", "production options must be empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, tc.path)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.source), 0600); err != nil {
				t.Fatal(err)
			}
			findings, err := scanPreparationTimeoutCallsites(root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && len(findings) != 0 || tc.want != "" && !strings.Contains(strings.Join(findings, "\n"), tc.want) {
				t.Fatalf("findings=%v, want %q", findings, tc.want)
			}
		})
	}
}

func TestPreparationTimeoutProductionCallsiteGuardErrors(t *testing.T) {
	root := t.TempDir()
	if _, err := scanPreparationTimeoutCallsites(filepath.Join(root, "missing")); err == nil {
		t.Error("missing root must fail closed")
	}
	if err := os.WriteFile(filepath.Join(root, "invalid.go"), []byte("invalid Go"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := scanPreparationTimeoutCallsites(root); err == nil {
		t.Error("parse error must fail closed")
	}
}
