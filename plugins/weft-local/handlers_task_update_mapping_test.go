package weftlocal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

// This structural guard deliberately derives the expected set from the schema,
// not a second hand-maintained list. Persistence is covered by the rename test;
// this guard checks every advertised field reaches the nested resolver mapping.
func TestTaskUpdateSchemaNestedMapping(t *testing.T) {
	schema := mcp.ActionSchemasByName(taskRenameSchema(t))["update"]
	props := schema["properties"].(map[string]any)["update_fields"].(map[string]any)["properties"].(map[string]any)
	if len(props) == 0 {
		t.Fatal("no update fields in schema")
	}
	file, err := parser.ParseFile(token.NewFileSet(), "handlers_core.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	mapped := map[string]bool{}
	var handler *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "handleTaskUpdate" {
			handler = fn
		}
	}
	if handler == nil {
		t.Fatal("handleTaskUpdate missing")
	}
	ast.Inspect(handler.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		if name, ok := assign.Lhs[0].(*ast.Ident); ok && name.Name == "nested" {
			if literal, ok := assign.Rhs[0].(*ast.CompositeLit); ok {
				for _, elt := range literal.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, keyOK := kv.Key.(*ast.Ident)
					value, valueOK := kv.Value.(*ast.SelectorExpr)
					if !keyOK || !valueOK {
						continue
					}
					source, ok := value.X.(*ast.Ident)
					if ok && source.Name == "nf" && value.Sel.Name == key.Name {
						mapped[key.Name] = true
					}
				}
			}
		}
		// Status has a named-string conversion before assignment. Require both the
		// nested destination and its nf.Status source in the enclosing handler.
		if dest, ok := assign.Lhs[0].(*ast.SelectorExpr); ok {
			if owner, ok := dest.X.(*ast.Ident); ok && owner.Name == "nested" && dest.Sel.Name == "Status" {
				ast.Inspect(handler.Body, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Status" {
						if src, ok := sel.X.(*ast.Ident); ok && src.Name == "nf" {
							mapped["Status"] = true
						}
					}
					return true
				})
			}
		}
		return true
	})
	nestedType := reflect.TypeOf(updateTaskParams{}.UpdateFields).Elem()
	for property := range props {
		t.Run(property, func(t *testing.T) {
			for _, field := range reflect.VisibleFields(nestedType) {
				if strings.Split(field.Tag.Get("json"), ",")[0] == property {
					if !mapped[field.Name] {
						t.Fatalf("schema property %q absent from handleTaskUpdate nested mapping (%s)", property, field.Name)
					}
					return
				}
			}
			t.Fatalf("schema property %q absent from nested request type", property)
		})
	}
}
