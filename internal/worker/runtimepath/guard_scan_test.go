package runtimepath

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"
)

type runtimeGuardValue struct {
	text, operation string
	workers         bool
}

// This scanner intentionally bounds its proof to syntax and simple local flow.
// It cannot resolve arbitrary function returns, reflection or runtime input.
func scanRuntimeSource(filename string, source []byte) ([]string, error) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, filename, source, 0)
	if err != nil {
		return nil, err
	}
	if filename == "internal/worker/runtimepath/runtimepath.go" {
		return nil, nil
	}
	imports := map[string]bool{}
	environmentImports := map[string]string{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path == "os" || path == "wefthq.dev/weft/internal/worker/runtimepath" {
			name := "os"
			if path != "os" {
				name = "runtimepath"
			}
			if imp.Name != nil {
				name = imp.Name.Name
			}
			environmentImports[name] = path
		}
		if path != "path/filepath" && path != "path" {
			continue
		}
		name := "filepath"
		if path == "path" {
			name = "path"
		}
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = true
	}
	// Exempt only the two independent expected-path call expressions on the RHS
	// of the resolver's named characterization comparisons, never its whole body.
	exempt := map[ast.Expr]bool{}
	if filename == "internal/worker/runtimepath/runtimepath_test.go" {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "TestRuntimeLayoutDefaultExpectations" {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				binary, ok := node.(*ast.BinaryExpr)
				if !ok || binary.Op != token.NEQ {
					return true
				}
				call, ok := binary.Y.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "Join" {
					return true
				}
				pkg, ok := selector.X.(*ast.Ident)
				if !ok || !imports[pkg.Name] || len(call.Args) < 3 || len(call.Args) > 4 {
					return true
				}
				first, ok := call.Args[0].(*ast.Ident)
				if !ok || first.Name != "h" {
					return true
				}
				expected := []string{".weft", "runtime", "workers"}
				for i, arg := range call.Args[1:] {
					literal, ok := arg.(*ast.BasicLit)
					if !ok {
						return true
					}
					value, _ := strconv.Unquote(literal.Value)
					if value != expected[i] {
						return true
					}
				}
				lhs := false
				if len(call.Args) == 3 {
					sel, ok := binary.X.(*ast.SelectorExpr)
					lhs = ok && sel.Sel.Name == "Root"
					if lhs {
						id, ok := sel.X.(*ast.Ident)
						lhs = ok && id.Name == "layout"
					}
				}
				if len(call.Args) == 4 {
					c, ok := binary.X.(*ast.CallExpr)
					if ok {
						sel, ok := c.Fun.(*ast.SelectorExpr)
						lhs = ok && sel.Sel.Name == "Workers"
						if lhs {
							id, ok := sel.X.(*ast.Ident)
							lhs = ok && id.Name == "layout"
						}
					}
				}
				if lhs {
					exempt[call] = true
				}
				return true
			})
		}
	}
	findings := []string{}
	currentFunction := ""
	environmentCounts := map[string]int{}
	environmentPositions := map[token.Pos]bool{}
	reported := map[token.Pos]bool{}
	report := func(expr ast.Expr, reason string) {
		if !reported[expr.Pos()] {
			reported[expr.Pos()] = true
			findings = append(findings, fmt.Sprintf("%s: %s", fs.Position(expr.Pos()), reason))
		}
	}
	checkPath := func(expr ast.Expr, value, reason string) {
		normalized := path.Clean(strings.ReplaceAll(value, "\\", "/"))
		marker := strings.Join([]string{".weft", "runtime"}, "/")
		if !strings.ContainsAny(normalized, "\n\t\r") && (strings.HasPrefix(normalized, marker) || strings.HasPrefix(normalized, "~/"+marker) || strings.HasPrefix(normalized, "/")) && strings.Contains(normalized, marker) {
			report(expr, reason)
		}
	}
	globals := map[string]runtimeGuardValue{}
	var evaluate func(ast.Expr, map[string]runtimeGuardValue) runtimeGuardValue
	evaluate = func(expr ast.Expr, values map[string]runtimeGuardValue) runtimeGuardValue {
		if exempt[expr] {
			return runtimeGuardValue{}
		}
		switch n := expr.(type) {
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				value, _ := strconv.Unquote(n.Value)
				checkPath(expr, value, "second literal runtime derivation")
				return runtimeGuardValue{text: value}
			}
		case *ast.Ident:
			return values[n.Name]
		case *ast.ParenExpr:
			return evaluate(n.X, values)
		case *ast.BinaryExpr:
			if n.Op == token.ADD {
				a, b := evaluate(n.X, values), evaluate(n.Y, values)
				value := a.text + b.text
				checkPath(expr, value, "second concatenated runtime derivation")
				return runtimeGuardValue{text: value}
			}
		case *ast.SelectorExpr:
			if pkg, ok := n.X.(*ast.Ident); ok {
				if environmentImports[pkg.Name] == "os" && (n.Sel.Name == "Getenv" || n.Sel.Name == "LookupEnv") {
					return runtimeGuardValue{operation: "runtime-env-" + n.Sel.Name}
				}
				if environmentImports[pkg.Name] == "wefthq.dev/weft/internal/worker/runtimepath" && n.Sel.Name == "Env" {
					return runtimeGuardValue{text: Env}
				}
			}
			if pkg, ok := n.X.(*ast.Ident); ok && imports[pkg.Name] {
				return runtimeGuardValue{operation: n.Sel.Name}
			}
		case *ast.CallExpr:
			selector, selected := n.Fun.(*ast.SelectorExpr)
			if selected && (selector.Sel.Name == "DefaultBaseDir" || selector.Sel.Name == "BaseDir" || selector.Sel.Name == "Workers") {
				return runtimeGuardValue{workers: true}
			}
			operation := evaluate(n.Fun, values).operation
			args := make([]runtimeGuardValue, len(n.Args))
			for i, arg := range n.Args {
				args[i] = evaluate(arg, values)
			}
			if (operation == "runtime-env-Getenv" || operation == "runtime-env-LookupEnv") && len(args) == 1 && args[0].text == Env && !strings.HasSuffix(filename, "_test.go") && path.Dir(filename) != "internal/worker/runtimepath" {
				key := filename + "#" + currentFunction + "#" + strings.TrimPrefix(operation, "runtime-env-")
				if !environmentPositions[expr.Pos()] {
					environmentPositions[expr.Pos()] = true
					environmentCounts[key]++
				}
				if allowed := existingRuntimeReaders[key]; allowed == 0 || environmentCounts[key] > allowed {
					report(expr, "runtime selection read outside runtimepath")
				}
			}
			if operation == "Clean" && len(args) == 1 {
				value := args[0]
				value.text = path.Clean(strings.ReplaceAll(value.text, "\\", "/"))
				checkPath(expr, value.text, "second cleaned runtime derivation")
				return value
			}
			if operation == "Dir" && len(args) == 1 {
				if args[0].workers {
					report(expr, "runtime parent reconstructed from workers")
				}
				return runtimeGuardValue{}
			}
			if operation == "Join" {
				parts := []string{}
				workers := false
				for _, arg := range args {
					parts = append(parts, arg.text)
					workers = workers || arg.workers
				}
				joined := strings.ReplaceAll(strings.Join(parts, "/"), "\\", "/")
				checkPath(expr, joined, "second joined runtime derivation")
				components := strings.Split(path.Clean(joined), "/")
				for i, component := range components {
					if component == ".weft" && i+1 < len(components) && components[i+1] == "runtime" {
						report(expr, "second joined runtime derivation")
					}
					if workers && strings.Contains("/"+joined+"/", "/../") {
						report(expr, "runtime parent reconstructed with Join")
					}
				}
				return runtimeGuardValue{text: joined, workers: workers}
			}
		}
		return runtimeGuardValue{}
	}
	inspect := func(node ast.Node, values map[string]runtimeGuardValue) {
		ast.Inspect(node, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.ImportSpec:
				return false
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if i < len(n.Values) {
						values[name.Name] = evaluate(n.Values[i], values)
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && i < len(n.Rhs) {
						values[id.Name] = evaluate(n.Rhs[i], values)
					}
				}
			case ast.Expr:
				evaluate(n, values)
			}
			return true
		})
	}
	for _, decl := range file.Decls {
		if _, ok := decl.(*ast.FuncDecl); !ok {
			inspect(decl, globals)
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		values := map[string]runtimeGuardValue{}
		for k, v := range globals {
			values[k] = v
		}
		currentFunction = fn.Name.Name
		inspect(fn.Body, values)
	}
	for key, want := range existingRuntimeReaders {
		if strings.HasPrefix(key, filename+"#") && environmentCounts[key] != want {
			findings = append(findings, fmt.Sprintf("%s: stale runtime reader pin %s: got %d want %d", filename, key, environmentCounts[key], want))
		}
	}
	return findings, nil
}
