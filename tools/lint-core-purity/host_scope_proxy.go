package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
)

type scopeProxyExemption struct {
	allowed map[ast.Node]bool
	objects map[types.Object]bool
}

// workspaceProxyObjects is the sole scope exception: the exact object defined
// from args[1] in either command's RunE may be forwarded/echoed at the existing
// three kinds of transport sites. Permissions attach to individual syntax nodes
// referring to that object, never to its spelling or all uses of the object.
func workspaceProxyObjects(f *ast.File, info *types.Info, path string) scopeProxyExemption {
	out := scopeProxyExemption{map[ast.Node]bool{}, map[types.Object]bool{}}
	if path != "internal/cli/workspace.go" {
		return out
	}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || len(value.Values) != 1 {
				continue
			}
			command := value.Names[0].Name
			if command != "workspaceAssignCmd" && command != "workspaceUnassignCmd" {
				continue
			}
			init, ok := value.Values[0].(*ast.UnaryExpr)
			if !ok || init.Op != token.AND {
				continue
			}
			literal, ok := init.X.(*ast.CompositeLit)
			if !ok || !scopeNamedType(info.TypeOf(literal), "github.com/spf13/cobra", "Command") {
				continue
			}
			run, ok := scopeLiteralEntry(literal, "RunE").(*ast.FuncLit)
			if !ok {
				continue
			}
			definition := scopePositionalDefinition(run, info)
			if definition == nil {
				continue
			}
			object := info.Defs[definition]
			if object == nil {
				continue
			}
			out.objects[object] = true
			allowed := map[ast.Node]bool{definition: true}
			forwards, prints, results := 0, 0, 0
			ast.Inspect(run.Body, func(n ast.Node) bool {
				// A nested closure is a new execution context, not an existing output site.
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				switch x := n.(type) {
				case *ast.CompositeLit:
					if scopeNamedType(info.TypeOf(x), "wefthq.dev/weft/internal/plugin", "EntityRequest") && scopeLiteralString(scopeLiteralEntry(x, "Entity")) == "workspace_assignments" {
						body, ok := scopeLiteralEntry(x, "Body").(*ast.CompositeLit)
						if !ok || len(body.Elts) != 2 {
							break
						}
						key, id := scopeMapObjectEntry(body, "project_id", object, info)
						if id != nil && scopeMapEntry(body, "workspace_name") != nil {
							allowed[key] = true
							allowed[id] = true
							forwards++
						}
					}
				case *ast.CallExpr:
					if id := scopePrintfObject(x, command, object, info); id != nil {
						allowed[id] = true
						prints++
					}
					if command == "workspaceUnassignCmd" {
						if id := scopeFormatterObject(x, object, info); id != nil {
							allowed[id] = true
							results++
						}
					}
				}
				return true
			})
			wantResults := 0
			if command == "workspaceUnassignCmd" {
				wantResults = 1
			}
			// No broad exception for duplicated or newly added transport-looking sites.
			if forwards == 1 && prints == 1 && results == wantResults {
				for node := range allowed {
					out.allowed[node] = true
				}
			}
		}
	}
	return out
}

func scopePositionalDefinition(run *ast.FuncLit, info *types.Info) *ast.Ident {
	var args types.Object
	for _, field := range run.Type.Params.List {
		for _, id := range field.Names {
			if id.Name == "args" && types.Identical(info.TypeOf(id), types.NewSlice(types.Typ[types.String])) {
				args = info.Defs[id]
			}
		}
	}
	if args == nil {
		return nil
	}
	var found *ast.Ident
	for _, stmt := range run.Body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			continue
		}
		id, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			continue
		}
		index, ok := assign.Rhs[0].(*ast.IndexExpr)
		if !ok {
			continue
		}
		base, ok := index.X.(*ast.Ident)
		if !ok || info.Uses[base] != args {
			continue
		}
		offset, ok := index.Index.(*ast.BasicLit)
		if !ok || offset.Kind != token.INT || offset.Value != "1" {
			continue
		}
		if found != nil {
			return nil
		}
		found = id
	}
	return found
}

func scopePrintfObject(call *ast.CallExpr, command string, object types.Object, info *types.Info) *ast.Ident {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) != 3 {
		return nil
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "fmt" || fn.Name() != "Printf" {
		return nil
	}
	format := "Project %s assigned to workspace %q.\n"
	if command == "workspaceUnassignCmd" {
		format = "Project %s removed from workspace %q.\n"
	}
	if scopeLiteralString(call.Args[0]) != format {
		return nil
	}
	return scopeObjectIdentifier(call.Args[1], object, info)
}

func scopeFormatterObject(call *ast.CallExpr, object types.Object, info *types.Info) *ast.Ident {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() != types.MethodVal || selection.Obj().Name() != "PrintItem" || !scopeNamedType(selection.Recv(), "wefthq.dev/weft/internal/cli", "Formatter") {
		return nil
	}
	body, ok := call.Args[0].(*ast.CompositeLit)
	if !ok || len(body.Elts) != 3 {
		return nil
	}
	if scopeMapEntry(body, "workspace") == nil || scopeLiteralString(scopeMapEntry(body, "action")) != "unassigned" {
		return nil
	}
	_, id := scopeMapObjectEntry(body, "project", object, info)
	return id
}

func scopeNamedType(typ types.Type, path, name string) bool {
	if typ == nil {
		return false
	}
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	named, ok := types.Unalias(typ).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}

func scopeLiteralEntry(lit *ast.CompositeLit, name string) ast.Expr {
	for _, elt := range lit.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		id, ok := pair.Key.(*ast.Ident)
		if ok && id.Name == name {
			return pair.Value
		}
	}
	return nil
}

func scopeMapEntry(lit *ast.CompositeLit, key string) ast.Expr {
	for _, elt := range lit.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if ok && scopeLiteralString(pair.Key) == key {
			return pair.Value
		}
	}
	return nil
}

func scopeMapObjectEntry(lit *ast.CompositeLit, key string, object types.Object, info *types.Info) (ast.Expr, *ast.Ident) {
	for _, elt := range lit.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if ok && scopeLiteralString(pair.Key) == key {
			return pair.Key, scopeObjectIdentifier(pair.Value, object, info)
		}
	}
	return nil, nil
}

func scopeObjectIdentifier(expr ast.Expr, object types.Object, info *types.Info) *ast.Ident {
	id, ok := expr.(*ast.Ident)
	if ok && info.Uses[id] == object {
		return id
	}
	return nil
}

func scopeLiteralString(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return ""
	}
	return value
}
