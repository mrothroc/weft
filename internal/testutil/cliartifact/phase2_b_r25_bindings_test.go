//go:build unix

package cliartifact

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"strconv"
)

const bR25Core = "wefthq.dev/weft/core/execproc."

type bR25LifecycleBindings struct {
	cleanup, contextProducer, commandProducer, late *ast.CallExpr
	command                                         *ast.Ident
	wait, start, configure                          *ast.CallExpr
	calls                                           []*ast.CallExpr
}

// Resolve import spelling only, not an indirect value or target. A local object
// shadowing an imported package is never treated as the package.
func bR25PackageSelector(f *ast.File, expr ast.Expr) string {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || bR25NameBinding(f, id) != nil {
		return ""
	}
	for _, imp := range f.Imports {
		pkg, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return ""
		}
		name := path.Base(pkg)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if id.Name == name {
			return pkg + "." + sel.Sel.Name
		}
	}
	return ""
}
func bR25SameCommand(f *ast.File, expr ast.Expr, command *ast.Ident) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "cmd" && bR25NameBinding(f, id) == command
}
func bR25TopLevelCall(fn *ast.FuncDecl, call *ast.CallExpr) bool {
	assignment := func(s *ast.AssignStmt) bool {
		for _, rhs := range s.Rhs {
			if rhs == call {
				return true
			}
		}
		return false
	}
	for _, stmt := range fn.Body.List {
		switch s := stmt.(type) {
		case *ast.ExprStmt:
			if s.X == call {
				return true
			}
		case *ast.AssignStmt:
			if assignment(s) {
				return true
			}
		case *ast.IfStmt:
			if init, ok := s.Init.(*ast.AssignStmt); ok && assignment(init) {
				return true
			}
		}
	}
	return false
}

func bR25BindLifecycle(f *ast.File, fn *ast.FuncDecl, refusal bool) (bR25LifecycleBindings, error) {
	b := bR25LifecycleBindings{}
	if err := bR25ModelledBindings(fn); err != nil {
		return b, err
	}
	fail := func(why string) (bR25LifecycleBindings, error) {
		return b, fmt.Errorf("r25_refused: %s in %s", why, fn.Name.Name)
	}
	// E1: exactly two occurrences of the cleanup identifier: its unique local
	// context-factory binding and the immediately following, zero-arg defer.
	var bind *ast.AssignStmt
	bindIndex := -1
	for i, stmt := range fn.Body.List {
		a, ok := stmt.(*ast.AssignStmt)
		if !ok {
			continue
		}
		for _, lhs := range a.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name == "cancel" {
				if bind != nil {
					return fail("E1 context binding")
				}
				bind = a
				bindIndex = i
			}
		}
	}
	if bind == nil || bind.Tok != token.DEFINE || len(bind.Lhs) != 2 || len(bind.Rhs) != 1 {
		return fail("E1 context binding")
	}
	cleanupID, ok := bind.Lhs[1].(*ast.Ident)
	if !ok || cleanupID.Name != "cancel" {
		return fail("E1 context binding")
	}
	producer, ok := bind.Rhs[0].(*ast.CallExpr)
	if !ok {
		return fail("E1 context producer")
	}
	symbol := bR25PackageSelector(f, producer.Fun)
	if symbol != "context.WithTimeout" && symbol != "context.WithCancel" {
		return fail("E1 context producer")
	}
	if bindIndex+1 >= len(fn.Body.List) {
		return fail("E1 immediate defer")
	}
	deferred, ok := fn.Body.List[bindIndex+1].(*ast.DeferStmt)
	if !ok {
		return fail("E1 immediate defer")
	}
	id, ok := deferred.Call.Fun.(*ast.Ident)
	if !ok || id.Name != "cancel" || len(deferred.Call.Args) != 0 || deferred.Call.Ellipsis.IsValid() {
		return fail("E1 immediate defer")
	}
	uses := 0
	badUse := false
	ast.Inspect(fn, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "cancel" {
			uses++
			if id != cleanupID && id != deferred.Call.Fun {
				badUse = true
			}
		}
		return true
	})
	if uses != 2 || badUse {
		return fail("E1 cancel use")
	}
	b.cleanup = deferred.Call
	b.contextProducer = producer
	// Both paths own exactly one locally constructed exec.Cmd. Rebinding/shadowing
	// cmd is not an accepted way to change the command guarded below.
	var commandBind *ast.AssignStmt
	for _, stmt := range fn.Body.List {
		a, ok := stmt.(*ast.AssignStmt)
		if !ok || a.Tok != token.DEFINE || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
			continue
		}
		id, ok := a.Lhs[0].(*ast.Ident)
		if !ok || id.Name != "cmd" {
			continue
		}
		if commandBind != nil {
			return fail("E2 command binding")
		}
		commandBind = a
	}
	if commandBind == nil {
		return fail("E2 command binding")
	}
	commandID := commandBind.Lhs[0].(*ast.Ident)
	ctor, ok := commandBind.Rhs[0].(*ast.CallExpr)
	if !ok || bR25PackageSelector(f, ctor.Fun) != "os/exec.CommandContext" {
		return fail("E2 command binding")
	}
	b.command = commandID
	b.commandProducer = ctor
	badCommand := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "cmd" && bR25NameBinding(f, id) != b.command {
			badCommand = true
		}
		if a, ok := n.(*ast.AssignStmt); ok && a != commandBind {
			for _, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == "cmd" {
					badCommand = true
				}
			}
		}
		if call, ok := n.(*ast.CallExpr); ok {
			b.calls = append(b.calls, call)
		}
		return true
	})
	if badCommand {
		return fail("E2 command rebound or shadowed")
	}
	configurations, starts, waits := 0, 0, 0
	for _, call := range b.calls {
		switch bR25PackageSelector(f, call.Fun) {
		case bR25Core + "ConfigureCommand":
			configurations++
			b.configure = call
		case bR25Core + "StartObserved":
			starts++
			b.start = call
		case bR25Core + "WaitObserved":
			waits++
			b.wait = call
		}
	}
	if configurations != 1 || starts != 1 || waits != 1 {
		return fail("guarded configure/start/join count")
	}
	if len(b.configure.Args) != 2 || !bR25SameCommand(f, b.configure.Args[0], b.command) || bR25PackageSelector(f, b.configure.Args[1]) != bR25Core+"EngineTermination" {
		return fail("EngineTermination policy")
	}
	for _, call := range []*ast.CallExpr{b.start, b.wait} {
		if len(call.Args) != 2 || !bR25SameCommand(f, call.Args[1], b.command) {
			return fail("guarded command identity")
		}
	}
	if !bR25TopLevelCall(fn, b.configure) || !bR25TopLevelCall(fn, b.start) || !bR25TopLevelCall(fn, b.wait) || b.configure.Pos() > b.start.Pos() || b.start.Pos() > b.wait.Pos() {
		return fail("guarded lifecycle order")
	}
	// E2: the sole field call is a direct cmd.Cancel after join in this one probe.
	fields := []*ast.SelectorExpr{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Cancel" {
			fields = append(fields, sel)
		}
		return true
	})
	if fn.Name.Name != "testBR25ReapedRefusal" {
		if len(fields) != 0 {
			return fail("E2 field outside refusal probe")
		}
		return b, nil
	}
	if !refusal || len(fields) != 1 || !bR25SameCommand(f, fields[0].X, b.command) {
		return fail("E2 Cancel field use")
	}
	for _, call := range b.calls {
		if call.Fun == fields[0] {
			b.late = call
		}
	}
	if b.late == nil || len(b.late.Args) != 0 || b.late.Ellipsis.IsValid() || b.late.Pos() < b.wait.End() || !bR25TopLevelCall(fn, b.late) {
		return fail("E2 late direct Cancel")
	}
	return b, nil
}
