package builtins

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/sourcefiles"
)

// This guard resolves the shipped factory/constructor syntax, then checks each
// returned Execute recipe. It is intentionally fail-closed for unknown syntax,
// not a claim of arbitrary Go data-flow verification. Behavioral tests exercise
// the recipes too. Every shipped engine adapter is process-backed.
func TestEveryRegisteredAdapterUsesExecproc(t *testing.T) {
	root := filepath.Clean("../../..")
	if err := checkProcessRecipes(t, root); err != nil {
		t.Fatal(err)
	}
}

type recipeFunction struct {
	fn   *ast.FuncDecl
	file *ast.File
	pkg  string
	path string
}
type recipeGuard struct {
	functions map[string]recipeFunction
	methods   map[string]recipeFunction
	seen      map[string]bool
	ambiguous map[string]bool
}

func checkProcessRecipes(t *testing.T, root string) error {
	t.Helper()
	g := &recipeGuard{functions: map[string]recipeFunction{}, methods: map[string]recipeFunction{}, seen: map[string]bool{}, ambiguous: map[string]bool{}}
	var registrations []struct {
		call *ast.CallExpr
		f    recipeFunction
	}
	for _, rel := range sourcefiles.Go(t, root) {
		slashPath := "/" + rel
		if strings.HasSuffix(rel, "_test.go") || strings.Contains(slashPath, "/node_modules/") {
			continue
		}
		pkg := "wefthq.dev/weft/" + path.Dir(rel)
		sourcePath := filepath.Join(root, filepath.FromSlash(rel))
		f, err := parser.ParseFile(token.NewFileSet(), sourcePath, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			rf := recipeFunction{fn, f, pkg, sourcePath}
			if fn.Recv == nil {
				key := pkg + "." + fn.Name.Name
				if _, exists := g.functions[key]; exists {
					g.ambiguous[key] = true
				}
				g.functions[key] = rf
			} else {
				key := pkg + "." + recipeType(fn.Recv.List[0].Type) + "." + fn.Name.Name
				if _, exists := g.methods[key]; exists {
					g.ambiguous[key] = true
				}
				g.methods[key] = rf
			}
			var bad error
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if kv, ok := n.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "factories" {
						call, valid := kv.Value.(*ast.CallExpr)
						if !valid || recipeType(call.Fun) != "make" || len(call.Args) != 1 || fn.Name.Name != "NewExecutorRegistry" || pkg != "wefthq.dev/weft/internal/executor" {
							bad = fmt.Errorf("factory-map initialization outside empty registry constructor: %s", sourcePath)
						}
					}
				}
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "RegisterAdapter" {
						registrations = append(registrations, struct {
							call *ast.CallExpr
							f    recipeFunction
						}{call, rf})
					}
				}
				if a, ok := n.(*ast.AssignStmt); ok {
					for _, lhs := range a.Lhs {
						expr := lhs
						if index, ok := expr.(*ast.IndexExpr); ok {
							expr = index.X
						}
						if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "factories" && (filepath.Base(sourcePath) != "registry.go" || fn.Name.Name != "RegisterAdapter") {
							bad = fmt.Errorf("factory-map write outside registration owner: %s", sourcePath)
						}
					}
				}
				return true
			})
			if bad != nil {
				return bad
			}
		}
	}
	if len(registrations) == 0 {
		return fmt.Errorf("no production adapter registrations")
	}
	for _, r := range registrations {
		if len(r.call.Args) != 2 {
			return fmt.Errorf("unresolved registration in %s", r.f.path)
		}
		call, ok := r.call.Args[1].(*ast.CallExpr)
		if !ok {
			return fmt.Errorf("dynamic factory in %s", r.f.path)
		}
		target := g.callName(r.f, call.Fun)
		if err := g.constructor(target); err != nil {
			return fmt.Errorf("%s: %w", r.f.path, err)
		}
	}
	// Exported stdio factory is an independently configurable shipped surface.
	return g.constructor("wefthq.dev/weft/internal/executor/stdio.NewFactory")
}
func recipeType(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return recipeType(x.X)
	case *ast.UnaryExpr:
		return recipeType(x.X)
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return recipeType(x.X) + "." + x.Sel.Name
	}
	return ""
}
func (g *recipeGuard) callName(f recipeFunction, e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return f.pkg + "." + id.Name
	}
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok {
			for _, imp := range f.file.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				alias := filepath.Base(path)
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				if alias == id.Name {
					return path + "." + sel.Sel.Name
				}
			}
		}
	}
	return ""
}
func (g *recipeGuard) constructor(name string) error {
	if g.ambiguous[name] {
		return fmt.Errorf("multiple factory variants require explicit process proof: %s", name)
	}
	if g.seen[name] {
		return nil
	}
	g.seen[name] = true
	f, ok := g.functions[name]
	if !ok {
		return fmt.Errorf("unresolved factory/constructor %s", name)
	}
	return g.returns(f, f.fn.Body, map[string]ast.Expr{})
}
func (g *recipeGuard) returns(f recipeFunction, body *ast.BlockStmt, bindings map[string]ast.Expr) error {
	for _, stmt := range body.List {
		if a, ok := stmt.(*ast.AssignStmt); ok {
			for i, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(a.Rhs) {
					bindings[id.Name] = a.Rhs[i]
				}
			}
		}
		switch s := stmt.(type) {
		case *ast.IfStmt:
			if err := g.returns(f, s.Body, cloneRecipeBindings(bindings)); err != nil {
				return err
			}
			if s.Else != nil {
				if err := g.returns(f, &ast.BlockStmt{List: []ast.Stmt{s.Else}}, cloneRecipeBindings(bindings)); err != nil {
					return err
				}
			}
		case *ast.BlockStmt:
			if err := g.returns(f, s, cloneRecipeBindings(bindings)); err != nil {
				return err
			}
		case *ast.RangeStmt:
			if err := g.returns(f, s.Body, cloneRecipeBindings(bindings)); err != nil {
				return err
			}
		case *ast.ForStmt:
			if err := g.returns(f, s.Body, cloneRecipeBindings(bindings)); err != nil {
				return err
			}
		case *ast.ReturnStmt:
			if len(s.Results) == 0 {
				return fmt.Errorf("empty factory return in %s", f.path)
			}
			e := s.Results[0]
			if id, ok := e.(*ast.Ident); ok && id.Name == "nil" {
				if len(s.Results) == 2 {
					if last, ok := s.Results[1].(*ast.Ident); ok && last.Name == "nil" {
						return fmt.Errorf("nil successful factory return in %s", f.path)
					}
				}
				continue
			} // explicit refusal
			if err := g.returned(f, e, bindings); err != nil {
				return err
			}
		case *ast.SwitchStmt:
			for _, c := range s.Body.List {
				cc := c.(*ast.CaseClause)
				if err := g.returns(f, &ast.BlockStmt{List: cc.Body}, cloneRecipeBindings(bindings)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func cloneRecipeBindings(in map[string]ast.Expr) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
func (g *recipeGuard) returned(f recipeFunction, e ast.Expr, bindings map[string]ast.Expr) error {
	switch x := e.(type) {
	case *ast.FuncLit:
		return g.returns(f, x.Body, cloneRecipeBindings(bindings))
	case *ast.UnaryExpr:
		return g.returned(f, x.X, bindings)
	case *ast.Ident:
		if value, ok := bindings[x.Name]; ok {
			return g.returned(f, value, bindings)
		}
	case *ast.CompositeLit:
		name := g.callName(f, x.Type)
		if strings.HasSuffix(name, "/cliexec.CLIExecutor") {
			return g.cliOwner()
		}
		if id, ok := x.Type.(*ast.Ident); ok {
			method, ok := g.methods[f.pkg+"."+id.Name+".Execute"]
			if !ok {
				return fmt.Errorf("returned type has no resolved Execute: %s", id.Name)
			}
			return g.execute(method)
		}
	case *ast.CallExpr:
		return g.constructor(g.callName(f, x.Fun))
	}
	return fmt.Errorf("unresolved returned recipe %T in %s", e, f.path)
}
func (g *recipeGuard) cliOwner() error {
	if g.ambiguous["wefthq.dev/weft/internal/executor/cliexec.Run"] || g.ambiguous["wefthq.dev/weft/internal/executor/cliexec.CLIExecutor.Execute"] {
		return fmt.Errorf("ambiguous CLI process owner variants")
	}
	f, ok := g.functions["wefthq.dev/weft/internal/executor/cliexec.Run"]
	if !ok {
		return fmt.Errorf("CLI launch owner missing")
	}
	policy, launch := false, false
	ast.Inspect(f.fn.Body, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "TerminationPolicy" {
				policy = recipeType(kv.Value) == "execproc.EngineTermination"
			}
		}
		if call, ok := n.(*ast.CallExpr); ok && g.callName(f, call.Fun) == "wefthq.dev/weft/core/execproc.Run" {
			launch = true
		}
		return true
	})

	pump, ok := g.methods["wefthq.dev/weft/internal/executor/cliexec.CLIExecutor.Execute"]
	pumpLaunch := false
	if ok {
		for _, stmt := range pump.fn.Body.List {
			if goStmt, ok := stmt.(*ast.GoStmt); ok {
				if fn, ok := goStmt.Call.Fun.(*ast.FuncLit); ok {
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						if send, ok := n.(*ast.SendStmt); ok {
							if call, ok := send.Value.(*ast.CallExpr); ok && g.callName(pump, call.Fun) == "wefthq.dev/weft/internal/executor/cliexec.Run" {
								pumpLaunch = true
							}
						}
						return true
					})
				}
			}
		}
	}
	if !pumpLaunch {
		return fmt.Errorf("CLI Execute does not launch its shared process result pump")
	}
	if !policy || !launch {
		return fmt.Errorf("CLI recipe bypasses engine termination/execproc launch")
	}
	return nil
}
func (g *recipeGuard) execute(f recipeFunction) error {
	key := f.pkg + "." + recipeType(f.fn.Recv.List[0].Type) + ".Execute"
	if g.ambiguous[key] {
		return fmt.Errorf("multiple Execute variants require explicit process proof: %s", key)
	}
	if g.seen[key] {
		return nil
	}
	g.seen[key] = true
	if strings.HasSuffix(f.pkg, "/stdio") {
		configured, started, joined := false, false, false
		ast.Inspect(f.fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				switch g.callName(f, c.Fun) {
				case "wefthq.dev/weft/core/execproc.ConfigureCommand":
					configured = len(c.Args) == 2 && recipeType(c.Args[1]) == "execproc.EngineTermination"
				case "wefthq.dev/weft/core/execproc.StartObserved":
					started = true
				case "wefthq.dev/weft/core/execproc.WaitObserved":
					joined = true
				}
			}
			return true
		})
		if !configured || !started || !joined {
			return fmt.Errorf("stdio recipe bypasses observed engine launch/join")
		}
		return nil
	}
	return g.executionBlock(f, f.fn.Body, map[string]ast.Expr{}, false)
}
func (g *recipeGuard) executionBlock(f recipeFunction, b *ast.BlockStmt, bindings map[string]ast.Expr, launched bool) error {
	for _, stmt := range b.List {
		// Only an unconditional Run assignment dominates subsequent success returns.
		if a, ok := stmt.(*ast.AssignStmt); ok {
			for i, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(a.Rhs) {
					bindings[id.Name] = a.Rhs[i]
				}
				if i < len(a.Rhs) {
					if c, ok := a.Rhs[i].(*ast.CallExpr); ok && g.callName(f, c.Fun) == "wefthq.dev/weft/internal/executor/cliexec.Run" {
						if err := g.cliOwner(); err != nil {
							return err
						}
						launched = true
					}
				}
			}
		}
		switch s := stmt.(type) {
		case *ast.IfStmt:
			if err := g.executionBlock(f, s.Body, cloneRecipeBindings(bindings), launched); err != nil {
				return err
			}
			if s.Else != nil {
				if err := g.executionBlock(f, &ast.BlockStmt{List: []ast.Stmt{s.Else}}, cloneRecipeBindings(bindings), launched); err != nil {
					return err
				}
			}
		case *ast.BlockStmt:
			if err := g.executionBlock(f, s, cloneRecipeBindings(bindings), launched); err != nil {
				return err
			}
		case *ast.SwitchStmt:
			for _, c := range s.Body.List {
				if err := g.executionBlock(f, &ast.BlockStmt{List: c.(*ast.CaseClause).Body}, cloneRecipeBindings(bindings), launched); err != nil {
					return err
				}
			}
		case *ast.TypeSwitchStmt:
			for _, c := range s.Body.List {
				if err := g.executionBlock(f, &ast.BlockStmt{List: c.(*ast.CaseClause).Body}, cloneRecipeBindings(bindings), launched); err != nil {
					return err
				}
			}
		case *ast.ForStmt:
			if err := g.executionBlock(f, s.Body, cloneRecipeBindings(bindings), launched); err != nil {
				return err
			}
		case *ast.RangeStmt:
			if err := g.executionBlock(f, s.Body, cloneRecipeBindings(bindings), launched); err != nil {
				return err
			}
		case *ast.ReturnStmt:
			if len(s.Results) == 0 {
				return fmt.Errorf("unresolved named Execute return in %s", f.path)
			}
			if len(s.Results) == 1 {
				if c, ok := s.Results[0].(*ast.CallExpr); ok {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Execute" {
						if id, ok := sel.X.(*ast.Ident); ok {
							if value, ok := bindings[id.Name]; ok {
								return g.returned(f, value, bindings)
							}
						}
					}
				}
				return fmt.Errorf("unresolved Execute delegation in %s", f.path)
			}
			if len(s.Results) == 2 {
				if first, ok := s.Results[0].(*ast.Ident); ok && first.Name == "nil" {
					continue
				}
				if last, ok := s.Results[1].(*ast.Ident); ok && last.Name == "nil" && !launched {
					return fmt.Errorf("successful in-memory/unresolved Execute branch in %s", f.path)
				}
			}
		}
	}
	return nil
}

func TestProcessRecipeGuardRejectsUnknownReturnForms(t *testing.T) {
	for _, body := range []string{`return`, `if x {} else if y {return ch,nil}`, `switch x {case 1:return ch,nil}`, `for x {return ch,nil}`} {
		f, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "package fixture;func(e *Engine)Execute()(ch chan int, err error){"+body+"}", 0)
		if err != nil {
			t.Fatal(err)
		}
		rf := recipeFunction{fn: f.Decls[0].(*ast.FuncDecl), file: f, pkg: "fixture", path: "fixture.go"}
		g := &recipeGuard{}
		if err := g.executionBlock(rf, rf.fn.Body, map[string]ast.Expr{}, false); err == nil {
			t.Errorf("unknown successful return form accepted: %s", body)
		}
	}
}
