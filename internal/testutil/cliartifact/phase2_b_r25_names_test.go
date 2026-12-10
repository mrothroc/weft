//go:build unix

package cliartifact

import (
	"fmt"
	"go/ast"
	"go/token"
)

// Syntactic lexical bindings only. No func-value target is resolved. Parameters,
// declarations and short declarations identify the spelling a direct call uses;
// an unknown binding never acquires an allowlisted type.
func bR25NameBinding(f *ast.File, use *ast.Ident) *ast.Ident {
	var best *ast.Ident
	bestWidth := int(^uint(0) >> 1)
	var stack []ast.Node
	add := func(id *ast.Ident, start, end token.Pos) {
		if id.Name != use.Name {
			return
		}
		if id == use {
			best = id
			bestWidth = -1
			return
		}
		width := int(end - start)
		if bestWidth >= 0 && start <= use.Pos() && use.Pos() < end && width < bestWidth {
			best = id
			bestWidth = width
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		scope := func() ast.Node {
			for i := len(stack) - 2; i >= 0; i-- {
				switch p := stack[i].(type) {
				case *ast.IfStmt:
					if p.Init != nil && n.Pos() <= p.Init.End() {
						return p
					}
				case *ast.ForStmt:
					if p.Init != nil && n.Pos() <= p.Init.End() {
						return p
					}
				case *ast.BlockStmt:
					return p
				}
			}
			return f
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			add(x.Name, f.Pos(), f.End())
			for _, fields := range []*ast.FieldList{x.Type.Params, x.Type.Results} {
				if fields != nil {
					for _, field := range fields.List {
						for _, id := range field.Names {
							add(id, x.Pos(), x.End())
						}
					}
				}
			}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						add(id, x.End(), scope().End())
					}
				}
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				start := x.End()
				if scope() == f {
					start = f.Pos()
				}
				add(id, start, scope().End())
			}
		}
		return true
	})
	return best
}
func bR25FunctionBinding(f *ast.File, id *ast.Ident) bool {
	binding := bR25NameBinding(f, id)
	if binding == nil {
		return true
	} // separately allowlisted same-package function
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name == binding {
			return true
		}
	}
	return false
}

// Closed syntax grammar for the two lifecycle roots, checked BEFORE resolution.
// Modelled identifier introductions: the root's own explicitly typed parameters
// and results, plain := statements with one RHS, and local var ValueSpecs.
// Every other node defaults to refusal, rather than guessing whether a new
// language form introduces/shadows a name. The remaining listed nodes are only
// the non-binding expression/statement/type containers used by these roots.
func bR25ModelledBindings(fn *ast.FuncDecl) error {
	unsupported := func(form any) error {
		return fmt.Errorf("r25_refused: unsupported binding %T", form)
	}
	if fn.Recv != nil {
		return unsupported(fn.Recv)
	}
	if fn.Type.TypeParams != nil {
		return unsupported(fn.Type.TypeParams)
	}
	results := map[string]bool{}
	if fn.Type.Results != nil {
		for _, field := range fn.Type.Results.List {
			for _, id := range field.Names {
				results[id.Name] = true
			}
		}
	}
	introduced := func(id *ast.Ident) error {
		if results[id.Name] && id.Name != "_" {
			return fmt.Errorf("r25_refused: unsupported binding named result %s", id.Name)
		}
		return nil
	}
	var failure error
	ast.Inspect(fn, func(n ast.Node) bool {
		if failure != nil || n == nil {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x != fn {
				failure = unsupported(n)
			}
		case *ast.FuncType:
			if x != fn.Type {
				failure = unsupported(n)
			}
		case *ast.AssignStmt:
			switch x.Tok {
			case token.DEFINE:
				if len(x.Rhs) != 1 {
					failure = unsupported(n)
					break
				}
				for _, lhs := range x.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok {
						failure = unsupported(n)
						break
					}
					if err := introduced(id); err != nil {
						failure = err
						break
					}
				}
			case token.ASSIGN: // no new names; receiver/type checks remain closed below
			default:
				failure = unsupported(n)
			}
		case *ast.GenDecl:
			if x.Tok != token.VAR {
				failure = unsupported(n)
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				if err := introduced(id); err != nil {
					failure = err
					break
				}
			}
		case *ast.FieldList, *ast.Field, *ast.Ident, *ast.SelectorExpr,
			*ast.StarExpr, *ast.ArrayType, *ast.MapType, *ast.StructType,
			*ast.BlockStmt, *ast.ExprStmt, *ast.CallExpr, *ast.DeferStmt,
			*ast.UnaryExpr, *ast.BinaryExpr, *ast.CompositeLit, *ast.KeyValueExpr, *ast.BasicLit,
			*ast.DeclStmt, *ast.IfStmt, *ast.ReturnStmt:
			// Enumerated non-binding containers; all their children are inspected.
		default:
			failure = unsupported(n)
		}
		return failure == nil
	})
	return failure
}
